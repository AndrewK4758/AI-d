package tools

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ak/aid/backend/internal/config"
)

// JetBrainsIDEPort maps standard JetBrains IDE slugs to their default local
// MCP Server loopback port.
var JetBrainsIDEPort = map[string]int{
	"intellij":  64342,
	"clion":     64362,
	"datagrip":  64402,
	"goland":    64422,
	"phpstorm":  64442,
	"pycharm":   64462,
	"rider":     64482,
	"rubymine":  64502,
	"rustrover": 64522,
	"webstorm":  64542,
}

type JetBrainsCandidate struct {
	IDE               string
	Name              string
	Port              int
	URL               string
	Transport         string
	Reachable         bool
	AlreadyConfigured bool
	ToolCount         int
	ServerVersion     string
	Error             string
}

func configuredPorts(configured []config.MCPServerConfig) map[int]bool {
	out := make(map[int]bool)
	for _, sc := range configured {
		if strings.TrimSpace(sc.URL) == "" {
			continue
		}
		u, err := url.Parse(sc.URL)
		if err != nil {
			continue
		}
		if portStr := u.Port(); portStr != "" {
			if p, perr := strconv.Atoi(portStr); perr == nil && p > 0 {
				out[p] = true
			}
		}
	}
	return out
}

// DiscoverJetBrainsIDEs probes the standard JetBrains loopback MCP ports in
// parallel and returns all listening IDEs with MCP capability info.
func DiscoverJetBrainsIDEs(ctx context.Context, configured []config.MCPServerConfig) []JetBrainsCandidate {
	portsUsed := configuredPorts(configured)
	slugs := make([]string, 0, len(JetBrainsIDEPort))
	for slug := range JetBrainsIDEPort {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	var (
		mu         sync.Mutex
		wg         sync.WaitGroup
		candidates []JetBrainsCandidate
	)

	for _, slug := range slugs {
		port := JetBrainsIDEPort[slug]
		wg.Add(1)
		go func(ide string, p int) {
			defer wg.Done()
			addr := fmt.Sprintf("127.0.0.1:%d", p)
			dialer := net.Dialer{Timeout: 250 * time.Millisecond}
			conn, err := dialer.DialContext(ctx, "tcp", addr)
			if err != nil {
				return
			}
			_ = conn.Close()

			// noinspection HttpUrlsUsage
			streamURL := fmt.Sprintf("http://127.0.0.1:%d/stream", p)
			// noinspection HttpUrlsUsage
			sseURL := fmt.Sprintf("http://127.0.0.1:%d/sse", p)

			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			probe := ProbeMCPServer(probeCtx, config.MCPServerConfig{
				Name:      "jetbrains_" + ide,
				Transport: "streamable_http",
				URL:       streamURL,
			})
			chosenURL := streamURL
			chosenTransport := "streamable_http"
			if !probe.Connected {
				sseProbe := ProbeMCPServer(probeCtx, config.MCPServerConfig{
					Name:      "jetbrains_" + ide,
					Transport: "sse",
					URL:       sseURL,
				})
				if sseProbe.Connected {
					probe = sseProbe
					chosenURL = sseURL
					chosenTransport = "sse"
				}
			}
			cancel()

			cand := JetBrainsCandidate{
				IDE:               ide,
				Name:              "jetbrains_" + ide,
				Port:              p,
				URL:               chosenURL,
				Transport:         chosenTransport,
				Reachable:         true,
				AlreadyConfigured: portsUsed[p],
				ToolCount:         probe.ToolCount,
				ServerVersion:     probe.ServerVersion,
				Error:             probe.Error,
			}
			mu.Lock()
			candidates = append(candidates, cand)
			mu.Unlock()
		}(slug, port)
	}
	wg.Wait()
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].IDE < candidates[j].IDE
	})
	return candidates
}

// JetBrainsMCPServerConfig constructs a validated MCPServerConfig targeting a
// JetBrains IDE's local MCP Server endpoint.
func JetBrainsMCPServerConfig(ideSlug, rawURL, name, toolPolicy string) (config.MCPServerConfig, error) {
	ide := strings.ToLower(strings.TrimSpace(ideSlug))
	targetURL := strings.TrimSpace(rawURL)
	if targetURL == "" {
		port, ok := JetBrainsIDEPort[ide]
		if !ok {
			if ide == "" {
				return config.MCPServerConfig{}, fmt.Errorf("ide or url is required")
			}
			return config.MCPServerConfig{}, fmt.Errorf("unknown jetbrains ide %q", ideSlug)
		}
		// noinspection HttpUrlsUsage
		targetURL = fmt.Sprintf("http://127.0.0.1:%d/stream", port)
	}
	if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
		return config.MCPServerConfig{}, fmt.Errorf("url must start with http:// or https://")
	}

	srvName := strings.TrimSpace(name)
	if srvName == "" {
		if ide != "" {
			srvName = "jetbrains_" + ide
		} else {
			srvName = "jetbrains"
		}
	}
	policy := strings.TrimSpace(toolPolicy)
	if policy == "" {
		policy = "ask_user"
	}
	transport := "streamable_http"
	if u, err := url.Parse(targetURL); err == nil && strings.HasSuffix(strings.ToLower(strings.TrimRight(u.Path, "/")), "/sse") {
		transport = "sse"
	}
	enabled := true
	return config.MCPServerConfig{
		Name:       srvName,
		Enabled:    &enabled,
		Transport:  transport,
		URL:        targetURL,
		ToolPolicy: policy,
	}, nil
}
