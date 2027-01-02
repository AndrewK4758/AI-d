package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/ak/aid/backend/internal/gateway/guard"
	"golang.org/x/net/html"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

const (
	defaultWebSearchMaxResults = 8
	maxWebSearchResults        = 20
	defaultWebTimeout          = 10 * time.Second
	defaultFetchMaxBytes       = 128 * 1024
	hardFetchMaxBytes          = 2 * 1024 * 1024
	maxSearchResponseBytes     = 2 * 1024 * 1024
	maxSnippetRunes            = 600
	defaultBraveBaseURL        = "https://api.search.brave.com"
	defaultTavilyBaseURL       = "https://api.tavily.com"
)

var blockedFetchPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT (RFC 6598)
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF Protocol Assignments
	netip.MustParsePrefix("198.18.0.0/15"), // Benchmarking (RFC 2544)
	netip.MustParsePrefix("240.0.0.0/4"),   // Reserved / broadcast
}

type WebSearchArgs struct {
	Query          string   `json:"query"`
	MaxResults     int      `json:"max_results,omitempty"`
	AllowedDomains []string `json:"allowed_domains,omitempty"`
}

type WebSearchHit struct {
	Title         string `json:"title"`
	URL           string `json:"url"`
	Snippet       string `json:"snippet"`
	PublishedDate string `json:"published_date,omitempty"`
}

type WebSearchResult struct {
	Provider   string         `json:"provider"`
	Query      string         `json:"query"`
	Results    []WebSearchHit `json:"results"`
	ArtifactID string         `json:"artifact_id,omitempty"`
	Offloaded  bool           `json:"offloaded,omitempty"`
}

type WebFetchArgs struct {
	URL      string `json:"url"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

type WebFetchResult struct {
	URL         string `json:"url"`
	FinalURL    string `json:"final_url"`
	StatusCode  int    `json:"status_code"`
	ContentType string `json:"content_type"`
	Title       string `json:"title,omitempty"`
	Content     string `json:"content"`
	Truncated   bool   `json:"truncated,omitempty"`
	ArtifactID  string `json:"artifact_id,omitempty"`
	Offloaded   bool   `json:"offloaded,omitempty"`
}

// IsBlockedFetchIP reports whether addr is non-public or unsafe for model-driven web_fetch.
func IsBlockedFetchIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	for _, pfx := range blockedFetchPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// NewSSRFGuardedHTTPClient returns an HTTP client that resolves DNS before dialing,
// rejects non-public/metadata IPs (including after redirects and IPv4-mapped IPv6),
// dials the verified IP literal directly to prevent DNS rebinding, and bypasses env proxies.
func NewSSRFGuardedHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = defaultWebTimeout
	}
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid fetch address %q: %w", addr, err)
			}
			var verified []netip.Addr
			if ip, perr := netip.ParseAddr(host); perr == nil {
				if IsBlockedFetchIP(ip) {
					return nil, fmt.Errorf("blocked fetch destination IP %s", ip)
				}
				verified = []netip.Addr{ip.Unmap()}
			} else {
				ips, lerr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
				if lerr != nil {
					return nil, fmt.Errorf("resolve fetch host %q: %w", host, lerr)
				}
				if len(ips) == 0 {
					return nil, fmt.Errorf("fetch host %q resolved to no addresses", host)
				}
				for _, ip := range ips {
					if IsBlockedFetchIP(ip) {
						return nil, fmt.Errorf("blocked fetch destination IP %s for host %q", ip, host)
					}
					verified = append(verified, ip.Unmap())
				}
			}
			var lastErr error
			for _, ip := range verified {
				target := net.JoinHostPort(ip.String(), port)
				conn, derr := dialer.DialContext(ctx, network, target)
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("failed to dial %q", addr)
			}
			return nil, lastErr
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: redirectGuard(5),
	}
}

func redirectGuard(maxHops int) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxHops {
			return fmt.Errorf("stopped after %d redirects", maxHops)
		}
		if err := validateHTTPURL(req.URL); err != nil {
			return fmt.Errorf("invalid redirect target: %w", err)
		}
		return nil
	}
}

func validateHTTPURL(u *url.URL) error {
	if u == nil {
		return errors.New("URL is empty")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q (expected http or https)", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return errors.New("URL host is required")
	}
	if u.User != nil {
		return errors.New("URL userinfo is not allowed")
	}
	return nil
}

func buildWebTools(opts PackOptions) ([]tool.Tool, error) {
	searchTool, err := functiontool.New(functiontool.Config{
		Name:        "web_search",
		Description: "Search the web using the configured provider (searxng, brave, or tavily) and return titles, URLs, and snippets. Requires network capability approval.",
	}, func(ctx agent.Context, args WebSearchArgs) (WebSearchResult, error) {
		return executeWebSearch(ctx, opts, args)
	})
	if err != nil {
		return nil, err
	}

	fetchTool, err := functiontool.New(functiontool.Config{
		Name:        "web_fetch",
		Description: "Fetch an http(s) URL (blocking private/loopback/metadata IPs), extract readable text from HTML, scrub secrets, and spill outputs over 8 KiB to artifact_read. Requires network capability approval.",
	}, func(ctx agent.Context, args WebFetchArgs) (WebFetchResult, error) {
		return executeWebFetch(ctx, opts, args)
	})
	if err != nil {
		return nil, err
	}

	return []tool.Tool{searchTool, fetchTool}, nil
}

func executeWebSearch(ctx agent.Context, opts PackOptions, args WebSearchArgs) (WebSearchResult, error) {
	if !opts.WebSearch.Enabled {
		return WebSearchResult{}, errors.New("web_search is disabled (fail closed)")
	}
	if ctx == nil || opts.NetworkGrants == nil || !opts.NetworkGrants.Consume(ctx.FunctionCallID()) {
		return WebSearchResult{}, errors.New("web_search denied: missing network capability grant (fail closed)")
	}
	rawQuery := strings.TrimSpace(args.Query)
	if rawQuery == "" {
		return WebSearchResult{}, errors.New("query is required")
	}
	domains, err := normalizeAllowedDomains(args.AllowedDomains)
	if err != nil {
		return WebSearchResult{}, err
	}
	if opts.Scanner == nil {
		return WebSearchResult{}, errors.New("secret scanner unavailable (fail closed)")
	}
	scrubbedQueryBytes, manifest, err := opts.Scanner.ScrubBytes([]byte(rawQuery))
	if err != nil {
		return WebSearchResult{}, fmt.Errorf("scrub web_search query (fail closed): %w", err)
	}
	if manifest.Count > 0 && opts.Scanner.Mode() == guard.ModeBlock {
		return WebSearchResult{}, errors.New("web_search query blocked: potential secret detected")
	}
	safeQuery := string(scrubbedQueryBytes)

	maxResults := opts.WebSearch.MaxResults
	if maxResults <= 0 {
		maxResults = defaultWebSearchMaxResults
	}
	if args.MaxResults > 0 {
		maxResults = args.MaxResults
	}
	if maxResults > maxWebSearchResults {
		maxResults = maxWebSearchResults
	}

	timeout := opts.WebSearch.Timeout
	if timeout <= 0 {
		timeout = defaultWebTimeout
	}
	client := opts.WebHTTPClient
	if client == nil {
		client = &http.Client{
			Timeout:       timeout,
			CheckRedirect: redirectGuard(3),
		}
	}

	provider := strings.ToLower(strings.TrimSpace(opts.WebSearch.Provider))
	var hits []WebSearchHit
	switch provider {
	case "searxng":
		hits, err = searchSearXNG(ctx, client, opts, safeQuery, domains)
	case "brave":
		hits, err = searchBrave(ctx, client, opts, safeQuery, maxResults, domains)
	case "tavily":
		hits, err = searchTavily(ctx, client, opts, safeQuery, maxResults, domains)
	default:
		return WebSearchResult{}, fmt.Errorf("unsupported web_search provider %q", opts.WebSearch.Provider)
	}
	if err != nil {
		return WebSearchResult{}, err
	}

	cleaned := make([]WebSearchHit, 0, len(hits))
	for _, h := range hits {
		if len(domains) > 0 && !urlMatchesAllowedDomains(h.URL, domains) {
			continue
		}
		title, terr := scrubTextFailClosed(opts.Scanner, h.Title)
		if terr != nil {
			return WebSearchResult{}, terr
		}
		snippet, serr := scrubTextFailClosed(opts.Scanner, truncateRunes(strings.TrimSpace(h.Snippet), maxSnippetRunes))
		if serr != nil {
			return WebSearchResult{}, serr
		}
		pubDate, perr := scrubTextFailClosed(opts.Scanner, strings.TrimSpace(h.PublishedDate))
		if perr != nil {
			return WebSearchResult{}, perr
		}
		cleaned = append(cleaned, WebSearchHit{
			Title:         strings.TrimSpace(title),
			URL:           strings.TrimSpace(h.URL),
			Snippet:       snippet,
			PublishedDate: pubDate,
		})
		if len(cleaned) >= maxResults {
			break
		}
	}

	res := WebSearchResult{
		Provider: provider,
		Query:    safeQuery,
		Results:  cleaned,
	}
	if opts.ArtifactService != nil {
		rawJSON, merr := json.Marshal(cleaned)
		if merr == nil && len(rawJSON) > OffloadThresholdBytes {
			_, artID, offloaded, oerr := OffloadIfOversized(ctx, opts.ArtifactService, opts.Scanner, opts.AppName, opts.UserID, opts.SessionID, "web_search", string(rawJSON))
			if oerr != nil {
				return WebSearchResult{}, oerr
			}
			if offloaded {
				res.ArtifactID = artID
				res.Offloaded = true
				kept := make([]WebSearchHit, 0, len(cleaned))
				size := 2
				for _, h := range cleaned {
					hb, _ := json.Marshal(h)
					if len(kept) > 0 && size+len(hb)+1 > OffloadThresholdBytes-512 {
						break
					}
					kept = append(kept, h)
					size += len(hb) + 1
				}
				res.Results = kept
			}
		}
	}
	return res, nil
}

func searchSearXNG(ctx context.Context, client *http.Client, opts PackOptions, query string, domains []string) ([]WebSearchHit, error) {
	base := strings.TrimRight(strings.TrimSpace(opts.WebSearch.BaseURL), "/")
	if base == "" {
		return nil, errors.New("web_search.base_url is required for searxng")
	}
	endpoint, err := url.Parse(base + "/search")
	if err != nil {
		return nil, fmt.Errorf("invalid searxng base_url: %w", err)
	}
	if err := validateHTTPURL(endpoint); err != nil {
		return nil, fmt.Errorf("invalid searxng base_url: %w", err)
	}
	q := endpoint.Query()
	q.Set("q", appendDomainFilter(query, domains))
	q.Set("format", "json")
	endpoint.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	body, err := doBoundedSearchRequest(client, opts.Scanner, req, "searxng")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			Snippet       string `json:"snippet"`
			PublishedDate string `json:"publishedDate"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode searxng response: %w", err)
	}
	out := make([]WebSearchHit, 0, len(payload.Results))
	for _, r := range payload.Results {
		snip := r.Content
		if strings.TrimSpace(snip) == "" {
			snip = r.Snippet
		}
		out = append(out, WebSearchHit{
			Title:         r.Title,
			URL:           r.URL,
			Snippet:       snip,
			PublishedDate: r.PublishedDate,
		})
	}
	return out, nil
}

func searchBrave(ctx context.Context, client *http.Client, opts PackOptions, query string, maxResults int, domains []string) ([]WebSearchHit, error) {
	envName := opts.WebSearch.ResolveAPIKeyEnv()
	apiKey := strings.TrimSpace(os.Getenv(envName))
	if apiKey == "" {
		return nil, fmt.Errorf("brave search API key env %q is unset or empty (fail closed)", envName)
	}
	base := strings.TrimRight(strings.TrimSpace(opts.WebSearch.BaseURL), "/")
	if base == "" {
		base = defaultBraveBaseURL
	}
	endpoint, err := url.Parse(base + "/res/v1/web/search")
	if err != nil {
		return nil, fmt.Errorf("invalid brave base_url: %w", err)
	}
	if err := validateHTTPURL(endpoint); err != nil {
		return nil, fmt.Errorf("invalid brave base_url: %w", err)
	}
	q := endpoint.Query()
	q.Set("q", appendDomainFilter(query, domains))
	q.Set("count", fmt.Sprintf("%d", maxResults))
	endpoint.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", apiKey)

	body, err := doBoundedSearchRequest(client, opts.Scanner, req, "brave")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				PageAge     string `json:"page_age"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode brave response: %w", err)
	}
	out := make([]WebSearchHit, 0, len(payload.Web.Results))
	for _, r := range payload.Web.Results {
		pub := r.PageAge
		if strings.TrimSpace(pub) == "" {
			pub = r.Age
		}
		out = append(out, WebSearchHit{
			Title:         r.Title,
			URL:           r.URL,
			Snippet:       r.Description,
			PublishedDate: pub,
		})
	}
	return out, nil
}

func searchTavily(ctx context.Context, client *http.Client, opts PackOptions, query string, maxResults int, domains []string) ([]WebSearchHit, error) {
	envName := opts.WebSearch.ResolveAPIKeyEnv()
	apiKey := strings.TrimSpace(os.Getenv(envName))
	if apiKey == "" {
		return nil, fmt.Errorf("tavily search API key env %q is unset or empty (fail closed)", envName)
	}
	base := strings.TrimRight(strings.TrimSpace(opts.WebSearch.BaseURL), "/")
	if base == "" {
		base = defaultTavilyBaseURL
	}
	endpoint, err := url.Parse(base + "/search")
	if err != nil {
		return nil, fmt.Errorf("invalid tavily base_url: %w", err)
	}
	if err := validateHTTPURL(endpoint); err != nil {
		return nil, fmt.Errorf("invalid tavily base_url: %w", err)
	}
	reqBody := struct {
		Query          string   `json:"query"`
		MaxResults     int      `json:"max_results"`
		SearchDepth    string   `json:"search_depth"`
		IncludeDomains []string `json:"include_domains,omitempty"`
	}{
		Query:          query,
		MaxResults:     maxResults,
		SearchDepth:    "basic",
		IncludeDomains: domains,
	}
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(rawReq))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	body, err := doBoundedSearchRequest(client, opts.Scanner, req, "tavily")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"published_date"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode tavily response: %w", err)
	}
	out := make([]WebSearchHit, 0, len(payload.Results))
	for _, r := range payload.Results {
		out = append(out, WebSearchHit{
			Title:         r.Title,
			URL:           r.URL,
			Snippet:       r.Content,
			PublishedDate: r.PublishedDate,
		})
	}
	return out, nil
}

func doBoundedSearchRequest(client *http.Client, scanner *guard.Scanner, req *http.Request, provider string) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s search request failed: %w", provider, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSearchResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", provider, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		if scanner != nil {
			if scrubbed, _, serr := scanner.ScrubBytes([]byte(snippet)); serr == nil {
				snippet = string(scrubbed)
			} else {
				snippet = "[scrubber error]"
			}
		} else {
			snippet = "[redacted]"
		}
		return nil, fmt.Errorf("%s search failed with HTTP %d: %s", provider, resp.StatusCode, snippet)
	}
	return body, nil
}

func executeWebFetch(ctx agent.Context, opts PackOptions, args WebFetchArgs) (WebFetchResult, error) {
	if !opts.WebSearch.Enabled {
		return WebFetchResult{}, errors.New("web_fetch is disabled (fail closed)")
	}
	if ctx == nil || opts.NetworkGrants == nil || !opts.NetworkGrants.Consume(ctx.FunctionCallID()) {
		return WebFetchResult{}, errors.New("web_fetch denied: missing network capability grant (fail closed)")
	}
	rawURL := strings.TrimSpace(args.URL)
	if rawURL == "" {
		return WebFetchResult{}, errors.New("url is required")
	}
	if strings.IndexFunc(rawURL, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return WebFetchResult{}, errors.New("url must not contain whitespace or control characters")
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return WebFetchResult{}, fmt.Errorf("invalid url: %w", err)
	}
	if err := validateHTTPURL(parsedURL); err != nil {
		return WebFetchResult{}, err
	}
	if opts.Scanner == nil {
		return WebFetchResult{}, errors.New("secret scanner unavailable (fail closed)")
	}
	_, manifest, err := opts.Scanner.ScrubBytes([]byte(rawURL))
	if err != nil {
		return WebFetchResult{}, fmt.Errorf("scrub web_fetch URL (fail closed): %w", err)
	}
	if manifest.Count > 0 {
		return WebFetchResult{}, errors.New("web_fetch URL blocked: potential secret detected")
	}

	timeout := opts.WebSearch.Timeout
	if timeout <= 0 {
		timeout = defaultWebTimeout
	}
	client := opts.WebHTTPClient
	if client == nil {
		client = NewSSRFGuardedHTTPClient(timeout)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return WebFetchResult{}, err
	}
	req.Header.Set("Accept", "text/html, text/plain, application/json, application/xml;q=0.9, */*;q=0.1")
	req.Header.Set("User-Agent", "aid/0.2.1")

	resp, err := client.Do(req)
	if err != nil {
		return WebFetchResult{}, fmt.Errorf("web_fetch request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		snippet := "[redacted]"
		if scrubbed, _, serr := opts.Scanner.ScrubBytes(errBody); serr == nil {
			snippet = strings.TrimSpace(string(scrubbed))
		}
		return WebFetchResult{}, fmt.Errorf("web_fetch failed with HTTP %d: %s", resp.StatusCode, snippet)
	}

	rawCT := strings.TrimSpace(resp.Header.Get("Content-Type"))
	mediaType := ""
	if rawCT != "" {
		mt, _, merr := mime.ParseMediaType(rawCT)
		if merr != nil {
			return WebFetchResult{}, fmt.Errorf("invalid Content-Type %q: %w", rawCT, merr)
		}
		mediaType = strings.ToLower(mt)
		if !isSupportedTextMediaType(mediaType) {
			return WebFetchResult{}, fmt.Errorf("unsupported Content-Type %q (binary or non-text content rejected)", mediaType)
		}
	}

	cfgMaxBytes := opts.WebSearch.FetchMaxBytes
	if cfgMaxBytes <= 0 {
		cfgMaxBytes = defaultFetchMaxBytes
	}
	if cfgMaxBytes > hardFetchMaxBytes {
		cfgMaxBytes = hardFetchMaxBytes
	}
	maxBytes := cfgMaxBytes
	if args.MaxBytes > 0 && args.MaxBytes < maxBytes {
		maxBytes = args.MaxBytes
	}

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return WebFetchResult{}, fmt.Errorf("read web_fetch body: %w", err)
	}
	truncated := false
	if len(rawBody) > maxBytes {
		truncated = true
		rawBody = rawBody[:maxBytes]
	}

	title := ""
	text := string(rawBody)
	if mediaType == "text/html" || mediaType == "application/xhtml+xml" {
		title, text = extractHTMLText(rawBody)
	}

	safeTitle, err := scrubTextFailClosed(opts.Scanner, title)
	if err != nil {
		return WebFetchResult{}, err
	}
	safeText, err := scrubTextFailClosed(opts.Scanner, text)
	if err != nil {
		return WebFetchResult{}, err
	}
	preview, artID, offloaded, err := OffloadIfOversized(ctx, opts.ArtifactService, opts.Scanner, opts.AppName, opts.UserID, opts.SessionID, "web_fetch", safeText)
	if err != nil {
		return WebFetchResult{}, err
	}
	finalURL := parsedURL.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return WebFetchResult{
		URL:         parsedURL.String(),
		FinalURL:    finalURL,
		StatusCode:  resp.StatusCode,
		ContentType: rawCT,
		Title:       strings.TrimSpace(safeTitle),
		Content:     preview,
		Truncated:   truncated,
		ArtifactID:  artID,
		Offloaded:   offloaded,
	}, nil
}

func isSupportedTextMediaType(mediaType string) bool {
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json",
		"application/xml",
		"application/xhtml+xml",
		"application/javascript",
		"application/yaml",
		"application/x-yaml":
		return true
	default:
		return false
	}
}

func scrubTextFailClosed(scanner *guard.Scanner, text string) (string, error) {
	if scanner == nil {
		return "", errors.New("secret scanner unavailable (fail closed)")
	}
	out, _, err := scanner.ScrubBytes([]byte(text))
	if err != nil {
		return "", fmt.Errorf("scrub web content (fail closed): %w", err)
	}
	return string(out), nil
}

func normalizeAllowedDomains(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, d := range raw {
		clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
		if clean == "" {
			return nil, errors.New("allowed_domains entry cannot be empty")
		}
		if strings.ContainsAny(clean, " \t\r\n/?#:@") {
			return nil, fmt.Errorf("invalid domain %q in allowed_domains", d)
		}
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out, nil
}

func appendDomainFilter(query string, domains []string) string {
	if len(domains) == 0 {
		return query
	}
	if len(domains) == 1 {
		return query + " site:" + domains[0]
	}
	parts := make([]string, len(domains))
	for i, d := range domains {
		parts[i] = "site:" + d
	}
	return query + " (" + strings.Join(parts, " OR ") + ")"
}

func urlMatchesAllowedDomains(rawURL string, domains []string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return false
	}
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "..."
}

func extractHTMLText(raw []byte) (title string, text string) {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return "", string(raw)
	}
	var titleBuf strings.Builder
	var textBuf strings.Builder
	var walk func(n *html.Node, inTitle bool)
	walk = func(n *html.Node, inTitle bool) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "svg", "template":
				return
			case "title":
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					walk(c, true)
				}
				return
			case "br":
				textBuf.WriteByte('\n')
				return
			}
			isBlock := isHTMLBlockElement(n.Data)
			if isBlock {
				textBuf.WriteByte('\n')
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, inTitle)
			}
			if isBlock {
				textBuf.WriteByte('\n')
			}
			return
		}
		if n.Type == html.TextNode {
			if inTitle {
				titleBuf.WriteString(n.Data)
			} else {
				textBuf.WriteString(n.Data)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inTitle)
		}
	}
	walk(doc, false)

	lines := strings.Split(textBuf.String(), "\n")
	cleanedLines := make([]string, 0, len(lines))
	prevBlank := true
	for _, ln := range lines {
		fields := strings.Fields(ln)
		if len(fields) == 0 {
			if !prevBlank {
				cleanedLines = append(cleanedLines, "")
				prevBlank = true
			}
			continue
		}
		cleanedLines = append(cleanedLines, strings.Join(fields, " "))
		prevBlank = false
	}
	for len(cleanedLines) > 0 && cleanedLines[len(cleanedLines)-1] == "" {
		cleanedLines = cleanedLines[:len(cleanedLines)-1]
	}
	titleClean := strings.Join(strings.Fields(titleBuf.String()), " ")
	return titleClean, strings.Join(cleanedLines, "\n")
}

func isHTMLBlockElement(tag string) bool {
	switch tag {
	case "p", "div", "li", "h1", "h2", "h3", "h4", "h5", "h6",
		"tr", "pre", "blockquote", "section", "article", "header", "footer", "main":
		return true
	default:
		return false
	}
}
