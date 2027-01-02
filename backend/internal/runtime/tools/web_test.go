package tools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/adkstore"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolconfirmation"
)

type webStubCtx struct {
	agent.Context
	callID string
}

func (c webStubCtx) FunctionCallID() string                              { return c.callID }
func (webStubCtx) ToolConfirmation() *toolconfirmation.ToolConfirmation  { return nil }
func (webStubCtx) Deadline() (time.Time, bool)                           { return time.Time{}, false }
func (webStubCtx) Done() <-chan struct{}                                 { return nil }
func (webStubCtx) Err() error                                            { return nil }
func (webStubCtx) Value(any) any                                         { return nil }

func findTool(t *testing.T, list []tool.Tool, name string) tool.Tool {
	t.Helper()
	for _, tl := range list {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("tool %q not found", name)
	return nil
}

func TestWebToolsNotRegisteredWhenDisabled(t *testing.T) {
	ws := t.TempDir()
	list, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: ws,
		WebSearch:     config.WebSearchConfig{Enabled: false},
	})
	if err != nil {
		t.Fatalf("BuildWorkspaceTools: %v", err)
	}
	for _, tl := range list {
		if tl.Name() == "web_search" || tl.Name() == "web_fetch" {
			t.Fatalf("tool %q must not be registered when web_search is disabled", tl.Name())
		}
	}
}

func TestWebSearchProvidersAndDomainFiltering(t *testing.T) {
	sc, err := guard.NewScanner(guard.ModeRedact, nil)
	if err != nil {
		t.Fatalf("NewScanner: %v", err)
	}

	t.Run("searxng", func(t *testing.T) {
		var gotPath, gotQuery, gotFormat string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotQuery = r.URL.Query().Get("q")
			gotFormat = r.URL.Query().Get("format")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"title": "Go Docs", "url": "https://go.dev/doc", "content": "Official docs", "publishedDate": "2026-01-01"},
					{"title": "Other", "url": "https://example.org/skip", "content": "Filtered out"},
				},
			})
		}))
		defer srv.Close()

		grants := tools.NewNetworkGrantStore()
		grants.Grant("call_sx")
		list, err := tools.BuildWorkspaceTools(tools.PackOptions{
			WorkspaceRoot: t.TempDir(),
			NetworkGrants: grants,
			Scanner:       sc,
			WebSearch: config.WebSearchConfig{
				Enabled:    true,
				Provider:   "searxng",
				BaseURL:    srv.URL,
				MaxResults: 5,
			},
		})
		if err != nil {
			t.Fatalf("BuildWorkspaceTools: %v", err)
		}
		tl := findTool(t, list, "web_search")
		ft := tl.(interface {
			Run(ctx agent.Context, args any) (map[string]any, error)
		})
		res, err := ft.Run(webStubCtx{callID: "call_sx"}, map[string]any{
			"query":           "golang",
			"allowed_domains": []any{"go.dev"},
		})
		if err != nil {
			t.Fatalf("web_search searxng: %v", err)
		}
		if gotPath != "/search" || gotFormat != "json" || !strings.Contains(gotQuery, "site:go.dev") {
			t.Fatalf("unexpected request: path=%q format=%q q=%q", gotPath, gotFormat, gotQuery)
		}
		raw, _ := json.Marshal(res)
		if !strings.Contains(string(raw), "go.dev/doc") || strings.Contains(string(raw), "example.org") {
			t.Fatalf("domain filtering failed: %s", string(raw))
		}
	})

	t.Run("brave", func(t *testing.T) {
		t.Setenv("BRAVE_API_KEY", "test-brave-token")
		var gotToken, gotCount string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/res/v1/web/search" {
				http.Error(w, "wrong path", http.StatusNotFound)
				return
			}
			gotToken = r.Header.Get("X-Subscription-Token")
			gotCount = r.URL.Query().Get("count")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"web": map[string]any{
					"results": []map[string]any{
						{"title": "Brave Hit", "url": "https://docs.rs/tokio", "description": "Async runtime", "page_age": "2d ago"},
					},
				},
			})
		}))
		defer srv.Close()

		grants := tools.NewNetworkGrantStore()
		grants.Grant("call_br")
		list, err := tools.BuildWorkspaceTools(tools.PackOptions{
			WorkspaceRoot: t.TempDir(),
			NetworkGrants: grants,
			Scanner:       sc,
			WebSearch: config.WebSearchConfig{
				Enabled:    true,
				Provider:   "brave",
				BaseURL:    srv.URL,
				MaxResults: 8,
			},
		})
		if err != nil {
			t.Fatalf("BuildWorkspaceTools: %v", err)
		}
		ft := findTool(t, list, "web_search").(interface {
			Run(ctx agent.Context, args any) (map[string]any, error)
		})
		res, err := ft.Run(webStubCtx{callID: "call_br"}, map[string]any{
			"query":       "tokio",
			"max_results": 3,
		})
		if err != nil {
			t.Fatalf("web_search brave: %v", err)
		}
		if gotToken != "test-brave-token" || gotCount != "3" {
			t.Fatalf("unexpected brave headers/params: token=%q count=%q", gotToken, gotCount)
		}
		raw, _ := json.Marshal(res)
		if !strings.Contains(string(raw), "Brave Hit") {
			t.Fatalf("unexpected brave result: %s", string(raw))
		}
	})

	t.Run("tavily", func(t *testing.T) {
		t.Setenv("MY_TAVILY_KEY", "test-tavily-token")
		var gotAuth string
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/search" {
				http.Error(w, "bad method/path", http.StatusBadRequest)
				return
			}
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"title": "Tavily Hit", "url": "https://sub.example.com/page", "content": "Details", "published_date": "2026-05-01"},
				},
			})
		}))
		defer srv.Close()

		grants := tools.NewNetworkGrantStore()
		grants.Grant("call_tv")
		list, err := tools.BuildWorkspaceTools(tools.PackOptions{
			WorkspaceRoot: t.TempDir(),
			NetworkGrants: grants,
			Scanner:       sc,
			WebSearch: config.WebSearchConfig{
				Enabled:   true,
				Provider:  "tavily",
				BaseURL:   srv.URL,
				APIKeyEnv: "MY_TAVILY_KEY",
			},
		})
		if err != nil {
			t.Fatalf("BuildWorkspaceTools: %v", err)
		}
		ft := findTool(t, list, "web_search").(interface {
			Run(ctx agent.Context, args any) (map[string]any, error)
		})
		res, err := ft.Run(webStubCtx{callID: "call_tv"}, map[string]any{
			"query":           "bazel",
			"max_results":     4,
			"allowed_domains": []any{"example.com"},
		})
		if err != nil {
			t.Fatalf("web_search tavily: %v", err)
		}
		if gotAuth != "Bearer test-tavily-token" {
			t.Fatalf("Authorization = %q, want Bearer token", gotAuth)
		}
		if gotBody["search_depth"] != "basic" || gotBody["query"] != "bazel" {
			t.Fatalf("unexpected tavily body: %+v", gotBody)
		}
		raw, _ := json.Marshal(res)
		if !strings.Contains(string(raw), "Tavily Hit") {
			t.Fatalf("unexpected tavily result: %s", string(raw))
		}
	})

	t.Run("missing api key and upstream 500 fail closed", func(t *testing.T) {
		t.Setenv("BRAVE_API_KEY", "")
		grants := tools.NewNetworkGrantStore()
		grants.Grant("call_nokey")
		list, _ := tools.BuildWorkspaceTools(tools.PackOptions{
			WorkspaceRoot: t.TempDir(),
			NetworkGrants: grants,
			Scanner:       sc,
			WebSearch: config.WebSearchConfig{
				Enabled:  true,
				Provider: "brave",
			},
		})
		ft := findTool(t, list, "web_search").(interface {
			Run(ctx agent.Context, args any) (map[string]any, error)
		})
		if _, err := ft.Run(webStubCtx{callID: "call_nokey"}, map[string]any{"query": "test"}); err == nil {
			t.Fatalf("expected error when BRAVE_API_KEY is unset")
		}

		srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom sk-proj-SECRET12345678901234567890", http.StatusInternalServerError)
		}))
		defer srv500.Close()
		grants.Grant("call_500")
		list500, _ := tools.BuildWorkspaceTools(tools.PackOptions{
			WorkspaceRoot: t.TempDir(),
			NetworkGrants: grants,
			Scanner:       sc,
			WebSearch: config.WebSearchConfig{
				Enabled:  true,
				Provider: "searxng",
				BaseURL:  srv500.URL,
			},
		})
		ft500 := findTool(t, list500, "web_search").(interface {
			Run(ctx agent.Context, args any) (map[string]any, error)
		})
		_, err := ft500.Run(webStubCtx{callID: "call_500"}, map[string]any{"query": "test"})
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(err.Error(), "sk-proj-SECRET") {
			t.Fatalf("expected scrubbed HTTP 500 error, got: %v", err)
		}
	})
}

func TestWebSearchFailClosedGrantAndSecretScrubbing(t *testing.T) {
	canary := "sk-proj-CANARYSECRET0123456789ABCD"
	var hits atomic.Int32
	var lastQuery atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastQuery.Store(r.URL.Query().Get("q"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer srv.Close()

	redactSc, _ := guard.NewScanner(guard.ModeRedact, nil)
	blockSc, _ := guard.NewScanner(guard.ModeBlock, nil)
	grants := tools.NewNetworkGrantStore()

	// Missing grant denied.
	list, _ := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: t.TempDir(),
		NetworkGrants: grants,
		Scanner:       redactSc,
		WebSearch:     config.WebSearchConfig{Enabled: true, Provider: "searxng", BaseURL: srv.URL},
	})
	ft := findTool(t, list, "web_search").(interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	})
	if _, err := ft.Run(webStubCtx{callID: "no_grant"}, map[string]any{"query": "hello"}); err == nil {
		t.Fatalf("expected missing grant denied")
	}

	// Single-use grant consumed.
	grants.Grant("once")
	if _, err := ft.Run(webStubCtx{callID: "once"}, map[string]any{"query": "debug " + canary}); err != nil {
		t.Fatalf("expected granted call to succeed: %v", err)
	}
	if got, _ := lastQuery.Load().(string); strings.Contains(got, canary) {
		t.Fatalf("secret leaked in outbound query: %q", got)
	}
	if _, err := ft.Run(webStubCtx{callID: "once"}, map[string]any{"query": "replay"}); err == nil {
		t.Fatalf("expected reused grant denied")
	}

	// Nil scanner fails closed.
	grants.Grant("nil_sc")
	listNilSc, _ := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: t.TempDir(),
		NetworkGrants: grants,
		Scanner:       nil,
		WebSearch:     config.WebSearchConfig{Enabled: true, Provider: "searxng", BaseURL: srv.URL},
	})
	ftNilSc := findTool(t, listNilSc, "web_search").(interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	})
	if _, err := ftNilSc.Run(webStubCtx{callID: "nil_sc"}, map[string]any{"query": "hello"}); err == nil {
		t.Fatalf("expected nil scanner denied")
	}

	// Block mode refuses request and never hits server.
	before := hits.Load()
	grants.Grant("blk")
	listBlk, _ := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: t.TempDir(),
		NetworkGrants: grants,
		Scanner:       blockSc,
		WebSearch:     config.WebSearchConfig{Enabled: true, Provider: "searxng", BaseURL: srv.URL},
	})
	ftBlk := findTool(t, listBlk, "web_search").(interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	})
	if _, err := ftBlk.Run(webStubCtx{callID: "blk"}, map[string]any{"query": "key " + canary}); err == nil {
		t.Fatalf("expected block mode to reject secret query")
	}
	if hits.Load() != before {
		t.Fatalf("block mode must not issue HTTP request")
	}
}

func TestWebFetchExtractionScrubbingOffloadAndErrors(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "webfetch.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	sesSvc := adkstore.NewSessionService(db, sc)
	if _, err := sesSvc.Create(ctx, &session.CreateRequest{AppName: "aid", UserID: "local", SessionID: "ses_wf"}); err != nil {
		t.Fatalf("Create session: %v", err)
	}
	artSvc := adkstore.NewArtifactService(t.TempDir(), db)

	canary := "sk-proj-FETCHSECRET0123456789ABCD"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>Spec Page</title><style>.x{color:red}</style></head><body><script>alert(1)</script><h1>Heading</h1><p>Hello world ` + canary + `</p></body></html>`))
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.7 binary"))
		case "/large":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("HEAD\n" + strings.Repeat("payload line data\n", 700) + "TAIL\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	grants := tools.NewNetworkGrantStore()
	list, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot:   t.TempDir(),
		NetworkGrants:   grants,
		ArtifactService: artSvc,
		Scanner:         sc,
		AppName:         "aid",
		UserID:          "local",
		SessionID:       "ses_wf",
		WebHTTPClient:   srv.Client(),
		WebSearch: config.WebSearchConfig{
			Enabled:       true,
			Provider:      "searxng",
			BaseURL:       srv.URL,
			FetchMaxBytes: 64 * 1024,
		},
	})
	if err != nil {
		t.Fatalf("BuildWorkspaceTools: %v", err)
	}
	ft := findTool(t, list, "web_fetch").(interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	})

	// HTML extraction + secret scrubbing.
	grants.Grant("wf_html")
	res, err := ft.Run(webStubCtx{callID: "wf_html"}, map[string]any{"url": srv.URL + "/html"})
	if err != nil {
		t.Fatalf("web_fetch /html: %v", err)
	}
	if res["title"] != "Spec Page" {
		t.Fatalf("title = %v, want Spec Page", res["title"])
	}
	content, _ := res["content"].(string)
	if !strings.Contains(content, "Heading") || !strings.Contains(content, "Hello world") {
		t.Fatalf("missing extracted text: %q", content)
	}
	if strings.Contains(content, "alert(1)") || strings.Contains(content, "color:red") {
		t.Fatalf("script/style leaked into extracted text: %q", content)
	}
	if strings.Contains(content, canary) {
		t.Fatalf("secret leaked in web_fetch content: %q", content)
	}

	// Secret in URL blocked.
	grants.Grant("wf_urlsec")
	if _, err := ft.Run(webStubCtx{callID: "wf_urlsec"}, map[string]any{"url": srv.URL + "/html?token=" + canary}); err == nil {
		t.Fatalf("expected secret in URL rejected")
	}

	// Binary Content-Type rejected.
	grants.Grant("wf_pdf")
	if _, err := ft.Run(webStubCtx{callID: "wf_pdf"}, map[string]any{"url": srv.URL + "/pdf"}); err == nil {
		t.Fatalf("expected binary pdf rejected")
	}

	// Oversized output truncated and offloaded to ArtifactService.
	grants.Grant("wf_large")
	resLarge, err := ft.Run(webStubCtx{callID: "wf_large"}, map[string]any{"url": srv.URL + "/large", "max_bytes": 10000})
	if err != nil {
		t.Fatalf("web_fetch /large: %v", err)
	}
	if resLarge["truncated"] != true || resLarge["offloaded"] != true {
		t.Fatalf("expected truncated=true offloaded=true, got %+v", resLarge)
	}
	artID, _ := resLarge["artifact_id"].(string)
	if artID == "" {
		t.Fatalf("expected artifact_id populated")
	}
	if _, err := artSvc.Load(ctx, &artifact.LoadRequest{AppName: "aid", UserID: "local", SessionID: "ses_wf", FileName: artID}); err != nil {
		t.Fatalf("Load offloaded artifact: %v", err)
	}
}

func TestSSRFGuardBlocksPrivateAndRedirects(t *testing.T) {
	ipCases := []struct {
		ip      string
		blocked bool
	}{
		{"127.0.0.1", true},
		{"10.0.0.1", true},
		{"172.16.0.5", true},
		{"192.168.1.10", true},
		{"169.254.169.254", true},
		{"100.64.0.1", true},
		{"192.0.0.1", true},
		{"198.18.0.1", true},
		{"240.0.0.1", true},
		{"0.0.0.0", true},
		{"224.0.0.1", true},
		{"::1", true},
		{"fc00::1", true},
		{"fe80::1", true},
		{"::ffff:127.0.0.1", true},
		{"::ffff:169.254.169.254", true},
		{"93.184.216.34", false},
		{"2606:2800:220:1:248:1893:25c8:1946", false},
	}
	for _, tc := range ipCases {
		addr := netip.MustParseAddr(tc.ip)
		if got := tools.IsBlockedFetchIP(addr); got != tc.blocked {
			t.Errorf("IsBlockedFetchIP(%s) = %v, want %v", tc.ip, got, tc.blocked)
		}
	}

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("internal"))
	}))
	defer target.Close()

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redir.Close()

	// Default SSRF-guarded client blocks loopback directly and via redirect.
	guarded := tools.NewSSRFGuardedHTTPClient(2 * time.Second)
	if _, err := guarded.Get(target.URL); err == nil {
		t.Fatalf("expected SSRF client to block loopback URL")
	}
	if _, err := guarded.Get(redir.URL); err == nil {
		t.Fatalf("expected SSRF client to block redirect to loopback")
	}

	// web_fetch with nil WebHTTPClient rejects loopback, file://, and userinfo URLs.
	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	grants := tools.NewNetworkGrantStore()
	list, _ := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: t.TempDir(),
		NetworkGrants: grants,
		Scanner:       sc,
		WebSearch:     config.WebSearchConfig{Enabled: true, Provider: "brave"},
	})
	ft := findTool(t, list, "web_fetch").(interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	})
	for _, badURL := range []string{target.URL, "file:///etc/passwd", "https://user:pass@example.com/a"} {
		grants.Grant("bad")
		if _, err := ft.Run(webStubCtx{callID: "bad"}, map[string]any{"url": badURL}); err == nil {
			t.Fatalf("expected web_fetch to reject %q", badURL)
		}
	}
}
