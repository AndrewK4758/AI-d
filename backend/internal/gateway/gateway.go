package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway/cassette"
	"github.com/ak/aid/backend/internal/gateway/dialect"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/gateway/repair"
	"github.com/ak/aid/backend/internal/gateway/scheduler"
	"github.com/ak/aid/backend/internal/store"
)

// EventPublisher decouples Plane 1 from internal/control (and keeps zero ADK imports).
type EventPublisher interface {
	PublishEvent(topic, traceID, sessionID, runID string, payload map[string]any)
}

type TraceDetail struct {
	Trace               store.ProxyTraceRecord
	Repairs             []string
	RawToolPreview      string
	RepairedToolPreview string
	RequestPreview      string
	ResponsePreview     string
	cassetteData        *cassette.Cassette
}

type ReplayOutcome struct {
	CassetteSHA256 string
	Mode           string
	ModelServed    string
	Repairs        []string
	Thinking       string
	ToolCallsJSON  string
	TextPreview    string
	DurationMS     float64
}

type Options struct {
	Config       config.Config
	Store        store.Store
	Publisher    EventPublisher
	CassettesDir string
	HTTPClient   *http.Client
}

type Service struct {
	cfg        config.Config
	store      store.Store
	pub        EventPublisher
	scanner    *guard.Scanner
	scheduler  *scheduler.Scheduler
	prefixes   *ir.PrefixTracker
	cassettes  *cassette.Store
	httpClient *http.Client

	mu         sync.RWMutex
	details    map[string]*TraceDetail
	order      []string
	maxRing    int
	propsCache map[string]cachedProps
}

func New(opts Options) (*Service, error) {
	cfg := opts.Config
	custom := make([]guard.CustomRuleSpec, 0, len(cfg.Guardrails.CustomRules))
	for _, r := range cfg.Guardrails.CustomRules {
		custom = append(custom, guard.CustomRuleSpec{Name: r.Name, Pattern: r.Pattern})
	}
	sc, err := guard.NewScanner(guard.Mode(cfg.Guardrails.SecretMode), custom)
	if err != nil {
		return nil, fmt.Errorf("init secret scanner: %w", err)
	}
	cassDir := opts.CassettesDir
	if cassDir == "" {
		cassDir = cfg.Server.CassettesDir
	}
	if cassDir == "" {
		home, _ := os.UserHomeDir()
		cassDir = filepath.Join(home, ".local", "share", "aid", "cassettes")
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 0} // streaming safe; bounded per-request via ctx
	}
	return &Service{
		cfg:        cfg,
		store:      opts.Store,
		pub:        opts.Publisher,
		scanner:    sc,
		scheduler:  scheduler.New(cfg.Lanes, nil),
		prefixes:   ir.NewPrefixTracker(),
		cassettes:  cassette.NewStore(cassDir, sc),
		httpClient: hc,
		details:    make(map[string]*TraceDetail),
		maxRing:    128,
	}, nil
}

func (s *Service) LanesSnapshot() []scheduler.LaneStatus {
	s.mu.RLock()
	sched := s.scheduler
	s.mu.RUnlock()
	return sched.Snapshot()
}

// UpdateConfig hot-reloads guardrails, lanes, routes, and budgets without
// restarting the daemon or dropping in-flight trace buffers.
func (s *Service) UpdateConfig(cfg config.Config) error {
	if err := config.Validate(cfg); err != nil {
		return err
	}
	custom := make([]guard.CustomRuleSpec, 0, len(cfg.Guardrails.CustomRules))
	for _, r := range cfg.Guardrails.CustomRules {
		custom = append(custom, guard.CustomRuleSpec{Name: r.Name, Pattern: r.Pattern})
	}
	sc, err := guard.NewScanner(guard.Mode(cfg.Guardrails.SecretMode), custom)
	if err != nil {
		return fmt.Errorf("reinit secret scanner: %w", err)
	}
	sched := scheduler.New(cfg.Lanes, nil)
	s.mu.Lock()
	s.cfg = cfg
	s.scanner = sc
	s.scheduler = sched
	s.propsCache = nil
	s.mu.Unlock()
	return nil
}

func (s *Service) ProxyHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		s.handleInference(w, r, ir.DialectOpenAIChat)
	})
	mux.HandleFunc("POST /v1/responses", func(w http.ResponseWriter, r *http.Request) {
		s.handleInference(w, r, ir.DialectOpenAIResponses)
	})
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		s.handleInference(w, r, ir.DialectAnthropic)
	})
	mux.HandleFunc("POST /v1/messages/count_tokens", s.handleCountTokens)
	mux.HandleFunc("POST /v1/embeddings", s.handleEmbeddings)
	mux.HandleFunc("POST /v1beta/models/{spec}", s.handleGemini)
	return mux
}

func (s *Service) handleGemini(w http.ResponseWriter, r *http.Request) {
	spec := r.PathValue("spec")
	model, method, ok := strings.Cut(spec, ":")
	if !ok || model == "" || (method != "generateContent" && method != "streamGenerateContent") {
		writeProxyError(w, http.StatusNotFound, "invalid_gemini_path", "expected /v1beta/models/{model}:generateContent or :streamGenerateContent")
		return
	}
	s.handleInferenceWithOverride(w, r, ir.DialectGemini, model, method == "streamGenerateContent")
}

func (s *Service) handleModels(w http.ResponseWriter, r *http.Request) {
	candidates := s.modelsLanes()
	if len(candidates) == 0 {
		writeProxyError(w, http.StatusBadGateway, "no_lane", "no upstream lane configured with base_url")
		return
	}
	var lastErr string
	for _, cand := range candidates {
		url := strings.TrimRight(cand.laneCfg.BaseURL, "/") + "/v1/models"
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		applyAuthHeader(req, cand.laneCfg)
		resp, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = fmt.Sprintf("lane %s: %v", cand.laneName, err)
			continue
		}
		if resp.StatusCode >= 500 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			lastErr = fmt.Sprintf("lane %s status %d: %s", cand.laneName, resp.StatusCode, strings.TrimSpace(string(body)))
			continue
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		_ = resp.Body.Close()
		return
	}
	writeProxyError(w, http.StatusBadGateway, "upstream_unreachable", lastErr)
}

func (s *Service) configSnapshot() config.Config {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	return cfg
}

func (s *Service) modelsLanes() []routeCandidate {
	return s.modelsLanesFrom(s.configSnapshot())
}

func (s *Service) modelsLanesFrom(cfg config.Config) []routeCandidate {
	s.mu.RLock()
	sched := s.scheduler
	s.mu.RUnlock()
	snap := sched.Snapshot()
	stateByName := make(map[string]scheduler.CircuitState, len(snap))
	for _, ls := range snap {
		stateByName[ls.Name] = ls.State
	}
	var names []string
	for name, lc := range cfg.Lanes {
		if lc.BaseURL != "" && name != "local-gpu" {
			names = append(names, name)
		}
	}
	// Deterministic order: local-gpu first, then sorted lane names; skip open circuits first.
	var ordered []string
	if lc, ok := cfg.Lanes["local-gpu"]; ok && lc.BaseURL != "" {
		ordered = append(ordered, "local-gpu")
	}
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	ordered = append(ordered, names...)

	var healthy, degraded []routeCandidate
	for _, name := range ordered {
		cand := routeCandidate{laneName: name, laneCfg: cfg.Lanes[name]}
		if stateByName[name] == scheduler.CircuitOpen {
			degraded = append(degraded, cand)
		} else {
			healthy = append(healthy, cand)
		}
	}
	return append(healthy, degraded...)
}

func (s *Service) defaultModelsLane() (string, config.LaneConfig, bool) {
	return s.defaultModelsLaneFrom(s.configSnapshot())
}

func (s *Service) defaultModelsLaneFrom(cfg config.Config) (string, config.LaneConfig, bool) {
	lanes := s.modelsLanesFrom(cfg)
	if len(lanes) == 0 {
		return "", config.LaneConfig{}, false
	}
	return lanes[0].laneName, lanes[0].laneCfg, true
}

var ErrNoMatchingRoute = errors.New("no matching route")

type routeCandidate struct {
	laneName string
	laneCfg  config.LaneConfig
	model    string
}

type routeContext struct {
	RequestedModel   string
	HasTools         bool
	ContextTokens    int
	Endpoint         string
	RawEndpoint      string
	IgnorePredicates bool
}

func normalizedEndpoint(path string) string {
	trimmed := strings.TrimSpace(path)
	if strings.HasPrefix(trimmed, "/v1beta/models/") {
		return "/v1beta/models"
	}
	return trimmed
}

func matchRoute(m config.RouteMatchConfig, rc routeContext) bool {
	if m.RequiresTools != nil && rc.HasTools != *m.RequiresTools {
		return false
	}
	if m.MaxContextTokens > 0 && (rc.ContextTokens <= 0 || rc.ContextTokens > m.MaxContextTokens) {
		return false
	}
	if ep := strings.TrimSpace(m.Endpoint); ep != "" {
		if rc.Endpoint != ep && (rc.RawEndpoint == "" || rc.RawEndpoint != ep) {
			return false
		}
	}
	return true
}

func (s *Service) resolveCandidates(requestedModel string) []routeCandidate {
	cands, err := s.resolveCandidatesFor(routeContext{
		RequestedModel:   requestedModel,
		IgnorePredicates: true,
	})
	if err != nil {
		return nil
	}
	return cands
}

// resolveCandidatesFor evaluates route selection with deterministic 4-step
// precedence: (1) exact alias match (failing loud if declared but predicates
// reject), (2) direct lane/model target, (3) wildcard "*" match, and
// (4) default lane fallback.
func (s *Service) resolveCandidatesFor(rc routeContext) ([]routeCandidate, error) {
	cfg := s.configSnapshot()
	addSpec := func(out []routeCandidate, spec string) []routeCandidate {
		ln, m, ok := config.ParseTarget(spec)
		if !ok {
			return out
		}
		if lc, exists := cfg.Lanes[ln]; exists {
			out = append(out, routeCandidate{laneName: ln, laneCfg: lc, model: m})
		}
		return out
	}

	aliasDeclared := false
	for _, rt := range cfg.Routes {
		if rt.Alias != rc.RequestedModel {
			continue
		}
		aliasDeclared = true
		if rc.IgnorePredicates || matchRoute(rt.Match, rc) {
			var out []routeCandidate
			out = addSpec(out, rt.Primary)
			for _, fb := range rt.Fallbacks {
				out = addSpec(out, fb)
			}
			return out, nil
		}
	}
	if aliasDeclared {
		return nil, fmt.Errorf("%w: model %q did not match any configured route predicate for endpoint %q", ErrNoMatchingRoute, rc.RequestedModel, rc.Endpoint)
	}

	if ln, m, ok := config.ParseTarget(rc.RequestedModel); ok {
		if lc, exists := cfg.Lanes[ln]; exists {
			return []routeCandidate{{laneName: ln, laneCfg: lc, model: m}}, nil
		}
	}

	for _, rt := range cfg.Routes {
		if rt.Alias != "*" {
			continue
		}
		if rc.IgnorePredicates || matchRoute(rt.Match, rc) {
			var out []routeCandidate
			out = addSpec(out, rt.Primary)
			for _, fb := range rt.Fallbacks {
				out = addSpec(out, fb)
			}
			return out, nil
		}
	}

	if ln, lc, ok := s.defaultModelsLaneFrom(cfg); ok {
		return []routeCandidate{{laneName: ln, laneCfg: lc, model: rc.RequestedModel}}, nil
	}
	return nil, nil
}

func driverDialect(driver string, ingress ir.Dialect) ir.Dialect {
	switch strings.ToLower(driver) {
	case "anthropic":
		return ir.DialectAnthropic
	case "gemini":
		return ir.DialectGemini
	case "openai":
		if ingress == ir.DialectOpenAIResponses {
			return ir.DialectOpenAIResponses
		}
		return ir.DialectOpenAIChat
	default:
		return ir.DialectOpenAIChat
	}
}

func detectCallerTag(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("X-Aid-Client")); h != "" {
		return h
	}
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	switch {
	case strings.Contains(ua, "claude"):
		return "claude-code"
	case strings.Contains(ua, "codex"):
		return "codex"
	case strings.Contains(ua, "aider"):
		return "aider"
	case strings.Contains(ua, "opencode"):
		return "opencode"
	default:
		return "custom-app"
	}
}

func detectMode(r *http.Request) string {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("X-Aid-Mode"))) {
	case "record", "replay", "shadow":
		return strings.ToLower(strings.TrimSpace(r.Header.Get("X-Aid-Mode")))
	default:
		return "proxy"
	}
}

func (s *Service) handleInference(w http.ResponseWriter, r *http.Request, ingress ir.Dialect) {
	s.handleInferenceWithOverride(w, r, ingress, "", false)
}

func (s *Service) handleInferenceWithOverride(w http.ResponseWriter, r *http.Request, ingress ir.Dialect, modelOverride string, forceStream bool) {
	started := time.Now()
	traceID := newTraceID()
	// Stage 1: Attribution
	callerTag := detectCallerTag(r)
	mode := detectMode(r)
	sessionID := strings.TrimSpace(r.Header.Get("X-Aid-Session"))

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "read_body_error", err.Error())
		return
	}

	// Stage 2: Input Secret Guardrail (fail-closed)
	cfg := s.configSnapshot()
	s.mu.RLock()
	scanner := s.scanner
	s.mu.RUnlock()
	var revMap *guard.ReversibleMap
	if cfg.Guardrails.ReversibleMemoryMap && cfg.Guardrails.SecretMode == "redact" {
		revMap = guard.NewReversibleMap()
	}
	transformedStr, hits, blocked, err := scanner.ScanAndTransform(string(rawBody), revMap)
	if err != nil {
		writeProxyError(w, http.StatusInternalServerError, "guardrail_error", err.Error())
		return
	}
	if blocked {
		writeProxyError(w, http.StatusBadRequest, "secret_blocked", "request blocked by secret guardrail")
		return
	}
	redactionCount := int64(0)
	for _, h := range hits {
		redactionCount += int64(h.Count)
	}
	safeReqBody := []byte(transformedStr)

	// Stage 3: Parse metadata / prefix hash / KV status
	var parsedReq *ir.Request
	switch ingress {
	case ir.DialectAnthropic:
		parsedReq, err = dialect.ParseAnthropicRequest(safeReqBody)
	case ir.DialectOpenAIResponses:
		parsedReq, err = dialect.ParseOpenAIResponsesRequest(safeReqBody)
	case ir.DialectGemini:
		parsedReq, err = dialect.ParseGeminiRequest(modelOverride, safeReqBody)
	default:
		parsedReq, err = dialect.ParseOpenAIChatRequest(safeReqBody)
	}
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if modelOverride != "" && parsedReq.Model == "" {
		parsedReq.Model = modelOverride
	}
	if forceStream {
		parsedReq.Stream = true
	}
	kvStatus := s.prefixes.Classify(sessionID, parsedReq.PrefixHash, parsedReq.SystemToolsHash)

	scrubReqPreview, _, err := scanner.ScrubBytes(safeReqBody)
	if err != nil {
		writeProxyError(w, http.StatusInternalServerError, "guardrail_error", err.Error())
		return
	}

	// Offline replay mode (X-Aid-Mode: replay)
	if mode == "replay" {
		c, err := s.cassettes.FindMatch(parsedReq.Model, parsedReq.PrefixHash)
		if err != nil {
			c, err = s.cassettes.FindMatch("", parsedReq.PrefixHash)
		}
		if err != nil {
			writeProxyError(w, http.StatusNotFound, "cassette_not_found", "no matching recorded cassette for replay mode")
			return
		}
		s.serveCassetteReplay(w, c, ingress, parsedReq, traceID, sessionID, callerTag, kvStatus, redactionCount, scrubReqPreview, started)
		return
	}

	ctxTokens := len(safeReqBody) / 4
	if ctxTokens < 1 {
		ctxTokens = 1
	}
	candidates, routeErr := s.resolveCandidatesFor(routeContext{
		RequestedModel: parsedReq.Model,
		HasTools:       len(parsedReq.Tools) > 0,
		ContextTokens:  ctxTokens,
		Endpoint:       normalizedEndpoint(r.URL.Path),
		RawEndpoint:    r.URL.Path,
	})
	if routeErr != nil {
		writeProxyError(w, http.StatusBadGateway, "no_matching_route", routeErr.Error())
		return
	}
	if len(candidates) == 0 {
		writeProxyError(w, http.StatusBadGateway, "no_route", fmt.Sprintf("no route or lane for model %q", parsedReq.Model))
		return
	}
	allCandidates := candidates
	candidates, err = s.enforceBudget(r.Context(), sessionID, candidates)
	if err != nil {
		writeProxyError(w, http.StatusPaymentRequired, "budget_exceeded", err.Error())
		return
	}

	s.publish("proxy.trace.started", traceID, sessionID, "", map[string]any{
		"trace_id":         traceID,
		"caller_tag":       callerTag,
		"model_requested":  parsedReq.Model,
		"kv_prefix_status": kvStatus,
		"ingress_dialect":  string(ingress),
	})

	// Stage 4: Lane Scheduler, retries, and ordered failover
	var upstreamResp *http.Response
	var chosen routeCandidate
	var chosenBody []byte
	var egress ir.Dialect
	var fallbackHops int64
	var lastErr error
	var activeLease *scheduler.Lease

	for idx, cand := range candidates {
		egress = driverDialect(cand.laneCfg.Driver, ingress)
		upstreamBody, err := s.buildUpstreamBody(safeReqBody, parsedReq, ingress, egress, cand)
		if err != nil {
			lastErr = err
			continue
		}
		attempts := cand.laneCfg.Retries.MaxAttempts
		if attempts < 1 {
			attempts = 1
		}
		var candSucceeded bool
		for attempt := 0; attempt < attempts; attempt++ {
			lease, acqErr := s.scheduler.Acquire(r.Context(), cand.laneName, cand.model)
			if acqErr != nil {
				lastErr = acqErr
				break
			}
			endpoint := strings.TrimRight(cand.laneCfg.BaseURL, "/") + egressPath(egress, cand.model, parsedReq.Stream)
			upReq, reqErr := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(upstreamBody))
			if reqErr != nil {
				lease.Release(false)
				lastErr = reqErr
				break
			}
			upReq.Header.Set("Content-Type", "application/json")
			applyAuthHeader(upReq, cand.laneCfg)
			if ingress == egress {
				if beta := r.Header.Get("anthropic-beta"); beta != "" {
					upReq.Header.Set("anthropic-beta", beta)
				}
				if ver := r.Header.Get("anthropic-version"); ver != "" {
					upReq.Header.Set("anthropic-version", ver)
				}
			}

			resp, doErr := s.httpClient.Do(upReq)
			if doErr != nil || resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
				if doErr != nil {
					lastErr = doErr
				} else {
					body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
					_ = resp.Body.Close()
					lastErr = fmt.Errorf("upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
				}
				lease.Release(false)
				if attempt+1 < attempts && cand.laneCfg.Retries.BackoffBase > 0 {
					time.Sleep(cand.laneCfg.Retries.BackoffBase * time.Duration(1<<attempt))
				}
				continue
			}

			upstreamResp = resp
			chosen = cand
			chosenBody = upstreamBody
			activeLease = lease
			fallbackHops = int64(idx)
			candSucceeded = true
			break
		}
		if candSucceeded {
			break
		}
	}

	if upstreamResp == nil {
		msg := "all lanes failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		rec := store.ProxyTraceRecord{
			TraceID:        traceID,
			SessionID:      sessionID,
			CallerTag:      callerTag,
			Mode:           mode,
			IngressDialect: string(ingress),
			EgressDialect:  string(egress),
			Lane:           candidates[0].laneName,
			ModelRequested: parsedReq.Model,
			ModelServed:    "",
			PrefixHash:     parsedReq.PrefixHash,
			KVPrefixStatus: kvStatus,
			StatusCode:     http.StatusBadGateway,
			RepairsJSON:    "[]",
			RedactionCount: redactionCount,
			FallbackHops:   int64(len(candidates) - 1),
			CreatedAtNS:    started.UnixNano(),
		}
		s.persistTrace(rec, nil, "", "", string(scrubReqPreview), msg, nil)
		writeProxyError(w, http.StatusBadGateway, "upstream_failed", msg)
		return
	}
	// Managed explicitly so attempt-0 can be closed/released cleanly before retry-1.
	closeActiveUpstream := func(healthy bool) {
		if upstreamResp != nil {
			_ = upstreamResp.Body.Close()
			upstreamResp = nil
		}
		if activeLease != nil {
			activeLease.Release(healthy)
			activeLease = nil
		}
	}
	activeHealthy := true
	defer func() {
		if upstreamResp != nil {
			activeHealthy = upstreamResp.StatusCode < 500
		}
		closeActiveUpstream(activeHealthy)
	}()

	// Non-2xx client error passthrough (e.g. 400)
	if upstreamResp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(upstreamResp.Body, 1<<20))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upstreamResp.StatusCode)
		_, _ = w.Write(errBody)
		rec := store.ProxyTraceRecord{
			TraceID:        traceID,
			SessionID:      sessionID,
			CallerTag:      callerTag,
			Mode:           mode,
			IngressDialect: string(ingress),
			EgressDialect:  string(egress),
			Lane:           chosen.laneName,
			ModelRequested: parsedReq.Model,
			ModelServed:    chosen.model,
			PrefixHash:     parsedReq.PrefixHash,
			KVPrefixStatus: kvStatus,
			StatusCode:     int64(upstreamResp.StatusCode),
			RepairsJSON:    "[]",
			RedactionCount: redactionCount,
			FallbackHops:   fallbackHops,
			CreatedAtNS:    started.UnixNano(),
		}
		s.persistTrace(rec, nil, "", "", string(scrubReqPreview), string(errBody), nil)
		return
	}

	// Stage 5 & 6: Stream/process through Repair FSM + Outbound Guardrail
	// with single constrained retry when zero user bytes/tool calls/done flushed.
	retryEnabled := cfg.Guardrails.RetryOnMalformedTool && len(parsedReq.Tools) > 0
	var recordedChunks []cassette.SSEChunk
	var thinkingBuf, textBuf strings.Builder
	var toolCalls []ir.ToolCall
	var usage ir.UsageMetrics
	var ttftMS float64
	var repairs []string
	var rawPrev, repPrev string
	var attempt0RawPrev, attempt0SourceKind, attempt0Reason string
	var headersSent bool
	var flusher http.Flusher
	var retrySkippedPublished bool
	lastChunkAt := started
	isSSE := strings.Contains(upstreamResp.Header.Get("Content-Type"), "text/event-stream")
	finalStatusCode := upstreamResp.StatusCode

	failRetryDouble := func(reason, sourceKind string) {
		closeActiveUpstream(true)
		repairs = appendUniqueTag(repairs, "malformed_tool_retry_failed")
		repJSON, _ := json.Marshal(repairs)
		s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
			"trace_id":    traceID,
			"lane":        chosen.laneName,
			"model":       chosen.model,
			"attempt":     1,
			"source_kind": sourceKind,
			"reason":      reason,
			"outcome":     "failed",
		})
		s.persistTrace(store.ProxyTraceRecord{
			TraceID:        traceID,
			SessionID:      sessionID,
			CallerTag:      callerTag,
			Mode:           mode,
			IngressDialect: string(ingress),
			EgressDialect:  string(egress),
			Lane:           chosen.laneName,
			ModelRequested: parsedReq.Model,
			ModelServed:    chosen.model,
			PrefixHash:     parsedReq.PrefixHash,
			KVPrefixStatus: kvStatus,
			StatusCode:     http.StatusBadGateway,
			RepairsJSON:    string(repJSON),
			RedactionCount: redactionCount,
			FallbackHops:   fallbackHops,
			CreatedAtNS:    started.UnixNano(),
		}, repairs, attempt0RawPrev, "", string(scrubReqPreview), reason, nil)
		if headersSent {
			writeDialectSSEError(w, flusher, ingress, "malformed_tool_retry_failed", reason)
			return
		}
		writeProxyError(w, http.StatusBadGateway, "malformed_tool_retry_failed", reason)
	}

	if parsedReq.Stream && isSSE {
		writeHeaders := func() {
			if headersSent {
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.WriteHeader(http.StatusOK)
			flusher, _ = w.(http.Flusher)
			headersSent = true
		}

		// Reused across attempt 0 and retry 1 so live thinking never duplicates
		// message_start / response.created frames.
		anthEnc := dialect.NewAnthropicStreamEncoder("msg_"+traceID, chosen.model)
		respEnc := dialect.NewOpenAIResponsesStreamEncoder("resp_"+traceID, chosen.model)
		toolIdx := 0
		emittedToolCalls := 0
		doneEmitted := false

		for attempt := 0; attempt <= 1; attempt++ {
			fsm := repair.NewFSM(repair.Options{
				MaxRepairBufferBytes:        cfg.Guardrails.MaxRepairBufferBytes,
				TagLookaheadBytes:           cfg.Guardrails.TagLookaheadBytes,
				DeclaredTools:               parsedReq.Tools,
				CaptureMalformedOnZeroFlush: retryEnabled,
			})
			recordedChunks = nil
			var malformed *repair.MalformedToolAttempt
			isStructuredFailure := false

			emitNormalized := func(ev ir.StreamEvent) {
				if ev.Type == ir.EventToolCall && ev.ToolCall != nil && retryEnabled {
					repairedTC, valTags, valErr := repair.ValidateToolCall(*ev.ToolCall, parsedReq.Tools)
					if valErr != nil {
						rawTC := formatRawToolCall(ev.ToolCall)
						if attempt == 0 && fsm.FlushedUserBytes() == 0 && emittedToolCalls == 0 && !doneEmitted {
							malformed = &repair.MalformedToolAttempt{
								Raw:        rawTC,
								SourceKind: "structured_tool_call",
								Reason:     valErr.Error(),
							}
							isStructuredFailure = true
							return
						}
						if attempt == 1 {
							malformed = &repair.MalformedToolAttempt{
								Raw:        rawTC,
								SourceKind: "structured_tool_call",
								Reason:     valErr.Error(),
							}
							return
						}
						repairs = appendUniqueTag(repairs, "malformed_tool_unretryable")
						if !retrySkippedPublished {
							retrySkippedPublished = true
							s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
								"trace_id":    traceID,
								"lane":        chosen.laneName,
								"model":       chosen.model,
								"attempt":     0,
								"source_kind": "structured_tool_call",
								"reason":      valErr.Error(),
								"outcome":     "skipped_emitted_output",
							})
						}
						// Never emit an invalid structured tool_call; degrade to plain text
						// while draining the remainder of the stream and EventDone cleanly.
						ev = ir.StreamEvent{Type: ir.EventTextDelta, Text: rawTC}
					} else {
						*ev.ToolCall = repairedTC
						for _, t := range valTags {
							repairs = appendUniqueTag(repairs, t)
						}
					}
				}
				if ttftMS == 0 && (ev.Type == ir.EventTextDelta || ev.Type == ir.EventThinkingDelta || ev.Type == ir.EventToolCall) {
					ttftMS = float64(time.Since(started).Microseconds()) / 1000.0
				}
				switch ev.Type {
				case ir.EventThinkingDelta:
					thinkingBuf.WriteString(ev.Text)
					ev.Text = revMap.Restore(ev.Text)
				case ir.EventTextDelta:
					textBuf.WriteString(ev.Text)
					ev.Text = revMap.Restore(ev.Text)
				case ir.EventToolCall:
					if ev.ToolCall != nil {
						emittedToolCalls++
						fsm.MarkOutputEmitted()
						restoredArgs := revMap.Restore(string(ev.ToolCall.Arguments))
						ev.ToolCall.Arguments = json.RawMessage(restoredArgs)
						toolCalls = append(toolCalls, *ev.ToolCall)
					}
				case ir.EventUsage:
					if ev.Usage != nil {
						usage = *ev.Usage
					}
				case ir.EventDone:
					doneEmitted = true
				}

				var outStr string
				switch ingress {
				case ir.DialectAnthropic:
					outStr = anthEnc.Encode(ev)
				case ir.DialectOpenAIResponses:
					outStr = respEnc.Encode(ev)
				case ir.DialectGemini:
					outStr = dialect.EncodeGeminiSSEChunk(chosen.model, ev)
				default:
					outStr = dialect.EncodeOpenAISSEChunk("chatcmpl-"+traceID, chosen.model, ev, toolIdx)
					if ev.Type == ir.EventToolCall {
						toolIdx++
					}
				}
				if outStr != "" {
					writeHeaders()
					_, _ = io.WriteString(w, outStr)
					if flusher != nil {
						flusher.Flush()
					}
				}
			}

			reader := bufio.NewScanner(upstreamResp.Body)
			reader.Buffer(make([]byte, 64*1024), 4*1024*1024)
			oaiParser := dialect.NewOpenAIStreamParser()
			var eventName string
			var chunkSeq int
			for reader.Scan() && malformed == nil {
				line := reader.Text()
				if strings.HasPrefix(line, "event: ") {
					eventName = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
					continue
				}
				if !strings.HasPrefix(line, "data: ") {
					continue
				}
				data := strings.TrimPrefix(line, "data: ")
				now := time.Now()
				recordedChunks = append(recordedChunks, cassette.SSEChunk{
					Type:    "sse_chunk",
					Seq:     chunkSeq,
					DeltaMS: now.Sub(lastChunkAt).Milliseconds(),
					Raw:     "data: " + data + "\n\n",
				})
				chunkSeq++
				lastChunkAt = now

				rawEvents := parseDialectSSEEvents(egress, eventName, data, oaiParser)
				for _, re := range rawEvents {
					if re.Type == ir.EventTextDelta {
						for _, pe := range fsm.Feed(re.Text) {
							emitNormalized(pe)
							if malformed != nil {
								break
							}
						}
						if malformed == nil {
							if mt, ok := fsm.MalformedTool(); ok {
								malformed = &mt
								break
							}
						}
					} else if re.Type == ir.EventDone {
						for _, pe := range fsm.Flush() {
							emitNormalized(pe)
							if malformed != nil {
								break
							}
						}
						if malformed == nil {
							if mt, ok := fsm.MalformedTool(); ok {
								malformed = &mt
								break
							}
							emitNormalized(re)
						}
					} else {
						emitNormalized(re)
					}
					if malformed != nil {
						break
					}
				}
				eventName = ""
			}
			if malformed == nil {
				for _, re := range oaiParser.Flush() {
					if re.Type == ir.EventDone {
						for _, pe := range fsm.Flush() {
							emitNormalized(pe)
							if malformed != nil {
								break
							}
						}
						if malformed == nil {
							if mt, ok := fsm.MalformedTool(); ok {
								malformed = &mt
								break
							}
						}
					}
					if malformed != nil {
						break
					}
					emitNormalized(re)
					if malformed != nil {
						break
					}
				}
			}
			if malformed == nil {
				for _, pe := range fsm.Flush() {
					emitNormalized(pe)
					if malformed != nil {
						break
					}
				}
			}
			if malformed == nil {
				if mt, ok := fsm.MalformedTool(); ok {
					malformed = &mt
				}
			}

			for _, rTag := range fsm.Repairs() {
				repairs = appendUniqueTag(repairs, rTag)
			}
			if p := fsm.Previews(); len(p) > 0 && (attempt == 1 || rawPrev == "") {
				if attempt == 0 {
					rawPrev = p[0].Raw
				}
				repPrev = p[0].Repaired
			}
			if attempt == 0 && !retrySkippedPublished && retryEnabled && slices.Contains(fsm.Repairs(), "malformed_tool_unretryable") {
				retrySkippedPublished = true
				s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
					"trace_id":    traceID,
					"lane":        chosen.laneName,
					"model":       chosen.model,
					"attempt":     0,
					"source_kind": "text_tool_call",
					"reason":      "malformed tool call observed after user bytes flushed",
					"outcome":     "skipped_emitted_output",
				})
			}

			if attempt == 1 && (malformed != nil || slices.Contains(fsm.Repairs(), "malformed_tool_unretryable")) {
				reason := "malformed tool call on retry"
				if malformed != nil {
					reason = malformed.Reason
				}
				failRetryDouble(reason, attempt0SourceKind)
				return
			}

			if malformed != nil {
				if attempt == 0 {
					if retryEnabled && fsm.FlushedUserBytes() == 0 && emittedToolCalls == 0 && !doneEmitted {
						attempt0RawPrev = malformed.Raw
						attempt0SourceKind = malformed.SourceKind
						attempt0Reason = malformed.Reason
						closeActiveUpstream(true)
						retryBody, rbErr := dialect.BuildConstrainedRetryBody(chosenBody, parsedReq, egress, chosen.laneCfg.Driver, !isStructuredFailure)
						if rbErr != nil {
							failRetryDouble(rbErr.Error(), malformed.SourceKind)
							return
						}
						retryResp, retryLease, rErr := s.acquireAndPostRetry(r.Context(), r, chosen, ingress, egress, retryBody, true)
						if rErr != nil {
							failRetryDouble(rErr.Error(), malformed.SourceKind)
							return
						}
						upstreamResp = retryResp
						activeLease = retryLease
						finalStatusCode = retryResp.StatusCode
						continue
					}
					repairs = appendUniqueTag(repairs, "malformed_tool_unretryable")
					if !retrySkippedPublished && retryEnabled {
						retrySkippedPublished = true
						s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
							"trace_id":    traceID,
							"lane":        chosen.laneName,
							"model":       chosen.model,
							"attempt":     0,
							"source_kind": malformed.SourceKind,
							"reason":      malformed.Reason,
							"outcome":     "skipped_emitted_output",
						})
					}
					emitNormalized(ir.StreamEvent{Type: ir.EventTextDelta, Text: malformed.Raw})
				}
			}

			if attempt == 1 {
				repairs = appendUniqueTag(repairs, "malformed_tool_retry")
				rawPrev = attempt0RawPrev
				if repPrev == "" && len(toolCalls) > 0 {
					b, _ := json.Marshal(toolCalls[0])
					repPrev = string(b)
				}
				s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
					"trace_id":    traceID,
					"lane":        chosen.laneName,
					"model":       chosen.model,
					"attempt":     1,
					"source_kind": attempt0SourceKind,
					"reason":      attempt0Reason,
					"outcome":     "succeeded",
				})
			}
			break
		}

		writeHeaders()
		if ingress == ir.DialectOpenAIChat {
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	} else {
		for attempt := 0; attempt <= 1; attempt++ {
			rawResp, _ := io.ReadAll(io.LimitReader(upstreamResp.Body, 16<<20))
			recordedChunks = []cassette.SSEChunk{{
				Type:    "sse_chunk",
				Seq:     0,
				DeltaMS: time.Since(started).Milliseconds(),
				Raw:     string(rawResp),
			}}
			if ttftMS == 0 {
				ttftMS = float64(time.Since(started).Microseconds()) / 1000.0
			}

			res := extractNonStreamResponse(rawResp, egress)
			usage = res.Usage
			fsm := repair.NewFSM(repair.Options{
				MaxRepairBufferBytes:        cfg.Guardrails.MaxRepairBufferBytes,
				TagLookaheadBytes:           cfg.Guardrails.TagLookaheadBytes,
				DeclaredTools:               parsedReq.Tools,
				CaptureMalformedOnZeroFlush: retryEnabled,
			})
			var malformed *repair.MalformedToolAttempt
			isStructuredFailure := false
			structuredRepaired := false
			var validCalls []ir.ToolCall
			var invalidStructuredRaw []string
			var fsmText strings.Builder
			var fsmThinking strings.Builder
			if res.Thinking != "" {
				fsmThinking.WriteString(res.Thinking)
			}

			for _, ev := range append(fsm.Feed(res.Text), fsm.Flush()...) {
				switch ev.Type {
				case ir.EventThinkingDelta:
					fsmThinking.WriteString(ev.Text)
				case ir.EventTextDelta:
					fsmText.WriteString(ev.Text)
				case ir.EventToolCall:
					if ev.ToolCall != nil {
						validCalls = append(validCalls, *ev.ToolCall)
					}
				}
			}
			if mt, ok := fsm.MalformedTool(); ok {
				malformed = &mt
			}

			if retryEnabled {
				for _, tc := range res.ToolCalls {
					repairedTC, valTags, valErr := repair.ValidateToolCall(tc, parsedReq.Tools)
					if valErr != nil {
						rawTC := formatRawToolCall(&tc)
						invalidStructuredRaw = append(invalidStructuredRaw, rawTC)
						if malformed == nil {
							malformed = &repair.MalformedToolAttempt{
								Raw:        rawTC,
								SourceKind: "structured_tool_call",
								Reason:     valErr.Error(),
							}
							isStructuredFailure = true
						}
						continue
					}
					if len(valTags) > 0 {
						structuredRepaired = true
						for _, t := range valTags {
							repairs = appendUniqueTag(repairs, t)
						}
					}
					validCalls = append(validCalls, repairedTC)
				}
			} else {
				validCalls = append(validCalls, res.ToolCalls...)
			}

			for _, rTag := range fsm.Repairs() {
				repairs = appendUniqueTag(repairs, rTag)
			}
			if p := fsm.Previews(); len(p) > 0 {
				if attempt == 0 {
					rawPrev = p[0].Raw
				}
				repPrev = p[0].Repaired
			}
			if attempt == 0 && !retrySkippedPublished && retryEnabled && slices.Contains(fsm.Repairs(), "malformed_tool_unretryable") {
				retrySkippedPublished = true
				s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
					"trace_id":    traceID,
					"lane":        chosen.laneName,
					"model":       chosen.model,
					"attempt":     0,
					"source_kind": "text_tool_call",
					"reason":      "malformed tool call observed after user bytes flushed",
					"outcome":     "skipped_emitted_output",
				})
			}

			if attempt == 1 && retryEnabled && (malformed != nil || slices.Contains(fsm.Repairs(), "malformed_tool_unretryable")) {
				reason := "malformed tool call on retry"
				if malformed != nil {
					reason = malformed.Reason
				}
				failRetryDouble(reason, attempt0SourceKind)
				return
			}

			if malformed != nil && retryEnabled {
				if attempt == 0 && fsm.FlushedUserBytes() == 0 && len(validCalls) == 0 {
					attempt0RawPrev = malformed.Raw
					attempt0SourceKind = malformed.SourceKind
					attempt0Reason = malformed.Reason
					closeActiveUpstream(true)
					retryBody, rbErr := dialect.BuildConstrainedRetryBody(chosenBody, parsedReq, egress, chosen.laneCfg.Driver, !isStructuredFailure)
					if rbErr != nil {
						failRetryDouble(rbErr.Error(), malformed.SourceKind)
						return
					}
					retryResp, retryLease, rErr := s.acquireAndPostRetry(r.Context(), r, chosen, ingress, egress, retryBody, false)
					if rErr != nil {
						failRetryDouble(rErr.Error(), malformed.SourceKind)
						return
					}
					upstreamResp = retryResp
					activeLease = retryLease
					finalStatusCode = retryResp.StatusCode
					continue
				}
				repairs = appendUniqueTag(repairs, "malformed_tool_unretryable")
				if !retrySkippedPublished {
					retrySkippedPublished = true
					s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
						"trace_id":    traceID,
						"lane":        chosen.laneName,
						"model":       chosen.model,
						"attempt":     0,
						"source_kind": malformed.SourceKind,
						"reason":      malformed.Reason,
						"outcome":     "skipped_emitted_output",
					})
				}
				if len(invalidStructuredRaw) > 0 {
					for _, rawInv := range invalidStructuredRaw {
						fsmText.WriteString(rawInv)
					}
				} else if malformed.Raw != "" {
					fsmText.WriteString(malformed.Raw)
				}
			}

			if attempt == 1 {
				repairs = appendUniqueTag(repairs, "malformed_tool_retry")
				rawPrev = attempt0RawPrev
				if repPrev == "" && len(validCalls) > 0 {
					b, _ := json.Marshal(validCalls[0])
					repPrev = string(b)
				}
				s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
					"trace_id":    traceID,
					"lane":        chosen.laneName,
					"model":       chosen.model,
					"attempt":     1,
					"source_kind": attempt0SourceKind,
					"reason":      attempt0Reason,
					"outcome":     "succeeded",
				})
			}

			retryUsedFSMRepair := len(fsm.Previews()) > 0
			if ingress == egress && !retryUsedFSMRepair && !structuredRepaired && len(invalidStructuredRaw) == 0 {
				// Lossless byte-preserving response pass-through for non-streaming same-dialect calls.
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(finalStatusCode)
				_, _ = w.Write([]byte(revMap.Restore(string(rawResp))))
				textBuf.Write(rawResp)
				toolCalls = validCalls
				thinkingBuf.WriteString(fsmThinking.String())
			} else {
				thinkingBuf.WriteString(fsmThinking.String())
				textBuf.WriteString(fsmText.String())
				for i := range validCalls {
					validCalls[i].Arguments = json.RawMessage(revMap.Restore(string(validCalls[i].Arguments)))
				}
				toolCalls = validCalls
				restoredText := revMap.Restore(textBuf.String())
				restoredThinking := revMap.Restore(thinkingBuf.String())
				var encoded []byte
				switch ingress {
				case ir.DialectAnthropic:
					encoded = dialect.EncodeAnthropicJSON("msg_"+traceID, chosen.model, restoredThinking, restoredText, toolCalls, usage)
				case ir.DialectOpenAIResponses:
					encoded = dialect.EncodeOpenAIResponsesJSON("resp_"+traceID, chosen.model, restoredThinking, restoredText, toolCalls, usage)
				case ir.DialectGemini:
					encoded = dialect.EncodeGeminiJSON(chosen.model, restoredThinking, restoredText, toolCalls, usage)
				default:
					encoded = dialect.EncodeOpenAICompletionJSON("chatcmpl-"+traceID, chosen.model, restoredThinking, restoredText, toolCalls, usage)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(encoded)
			}
			break
		}
	}

	// Stage 7: Scrubbed Telemetry, SQLite persistence & Cassette save
	repairsJSONBytes, _ := json.Marshal(repairs)
	if len(repairs) == 0 {
		repairsJSONBytes = []byte("[]")
	}
	tcJSON, _ := json.Marshal(toolCalls)
	cass := &cassette.Cassette{
		Header: cassette.Header{
			IngressDialect: string(ingress),
			EgressDialect:  string(egress),
			Lane:           chosen.laneName,
			ModelServed:    chosen.model,
			PrefixHash:     parsedReq.PrefixHash,
		},
		Request: cassette.RequestRecord{Type: "request", Body: scrubReqPreview},
		Chunks:  recordedChunks,
		RepairedOutput: cassette.RepairedOutput{
			Type:           "repaired_output",
			RepairsApplied: repairs,
			Thinking:       thinkingBuf.String(),
			Text:           textBuf.String(),
			ToolCalls:      tcJSON,
		},
	}

	tokPerSec := s.finalizeStreamMetrics(context.Background(), traceID, sessionID, chosen, &usage, started)

	var cassetteSHA string
	if mode == "record" {
		if sum, err := s.cassettes.Save(*cass); err == nil {
			cassetteSHA = sum.CassetteSHA256
		}
	}

	rec := store.ProxyTraceRecord{
		TraceID:        traceID,
		SessionID:      sessionID,
		CallerTag:      callerTag,
		Mode:           mode,
		IngressDialect: string(ingress),
		EgressDialect:  string(egress),
		Lane:           chosen.laneName,
		ModelRequested: parsedReq.Model,
		ModelServed:    chosen.model,
		PrefixHash:     parsedReq.PrefixHash,
		KVPrefixStatus: kvStatus,
		StatusCode:     int64(finalStatusCode),
		InputTokens:    usage.InputTokens,
		OutputTokens:   usage.OutputTokens,
		CachedTokens:   usage.CachedInputTokens,
		TTFTMS:         ttftMS,
		TokensPerSec:   tokPerSec,
		CostUSD:        usage.EstimatedCostUSD,
		RepairsJSON:    string(repairsJSONBytes),
		RedactionCount: redactionCount,
		FallbackHops:   fallbackHops,
		CassetteSHA256: cassetteSHA,
		CreatedAtNS:    started.UnixNano(),
	}
	s.persistTrace(rec, repairs, rawPrev, repPrev, string(scrubReqPreview), textBuf.String(), cass)

	if mode == "shadow" {
		shadowTarget := strings.TrimSpace(r.Header.Get("X-Aid-Shadow-Model"))
		var shadowCand *routeCandidate
		if shadowTarget != "" {
			if sc := s.resolveCandidates(shadowTarget); len(sc) > 0 {
				shadowCand = &sc[0]
			}
		} else if len(allCandidates) > 1 {
			shadowCand = &allCandidates[1]
		}
		if shadowCand != nil {
			scCopy := *shadowCand
			reqCopy := *parsedReq
			reqCopy.Stream = false
			go s.runShadow(traceID, sessionID, callerTag, ingress, &reqCopy, safeReqBody, scrubReqPreview, scCopy, textBuf.Len(), len(toolCalls), time.Since(started).Milliseconds())
		}
	}
}

func (s *Service) runShadow(
	primaryTraceID, sessionID, callerTag string,
	ingress ir.Dialect,
	req *ir.Request,
	safeReqBody, scrubReqPreview []byte,
	cand routeCandidate,
	primaryTextLen, primaryToolCalls int,
	primaryDurMS int64,
) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	started := time.Now()
	egress := driverDialect(cand.laneCfg.Driver, ingress)
	body, err := s.buildUpstreamBody(safeReqBody, req, ingress, egress, cand)
	if err != nil {
		return
	}
	url := strings.TrimRight(cand.laneCfg.BaseURL, "/") + egressPath(egress, cand.model, false)
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	applyAuthHeader(upReq, cand.laneCfg)
	resp, err := s.httpClient.Do(upReq)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	res := extractNonStreamResponse(rawResp, egress)
	usage := res.Usage
	fsm := repair.NewFSM(repair.Options{
		MaxRepairBufferBytes: s.cfg.Guardrails.MaxRepairBufferBytes,
		TagLookaheadBytes:    s.cfg.Guardrails.TagLookaheadBytes,
		DeclaredTools:        req.Tools,
	})
	var textBuf strings.Builder
	var calls []ir.ToolCall
	for _, ev := range append(fsm.Feed(res.Text), fsm.Flush()...) {
		if ev.Type == ir.EventTextDelta {
			textBuf.WriteString(ev.Text)
		} else if ev.Type == ir.EventToolCall && ev.ToolCall != nil {
			calls = append(calls, *ev.ToolCall)
		}
	}
	calls = append(calls, res.ToolCalls...)
	cost := EstimateCostUSD(cand.laneCfg.Driver, cand.model, usage.InputTokens, usage.OutputTokens, usage.CachedInputTokens)
	shadowID := newTraceID()
	repairs := fsm.Repairs()
	repJSON, _ := json.Marshal(repairs)
	if len(repairs) == 0 {
		repJSON = []byte("[]")
	}
	s.persistTrace(store.ProxyTraceRecord{
		TraceID:        shadowID,
		SessionID:      sessionID,
		CallerTag:      callerTag,
		Mode:           "shadow",
		IngressDialect: string(ingress),
		EgressDialect:  string(egress),
		Lane:           cand.laneName,
		ModelRequested: req.Model,
		ModelServed:    cand.model,
		PrefixHash:     req.PrefixHash,
		KVPrefixStatus: "unknown",
		StatusCode:     int64(resp.StatusCode),
		InputTokens:    usage.InputTokens,
		OutputTokens:   usage.OutputTokens,
		TTFTMS:         float64(time.Since(started).Microseconds()) / 1000.0,
		CostUSD:        cost,
		RepairsJSON:    string(repJSON),
		CreatedAtNS:    started.UnixNano(),
	}, repairs, "", "", string(scrubReqPreview), textBuf.String(), nil)
	s.publish("proxy.shadow.done", shadowID, sessionID, "", map[string]any{
		"primary_trace_id":   primaryTraceID,
		"shadow_trace_id":    shadowID,
		"shadow_model":       cand.model,
		"primary_text_len":   primaryTextLen,
		"shadow_text_len":    textBuf.Len(),
		"primary_tool_calls": primaryToolCalls,
		"shadow_tool_calls":  len(calls),
		"tool_count_match":   primaryToolCalls == len(calls),
		"primary_ms":         primaryDurMS,
		"shadow_ms":          time.Since(started).Milliseconds(),
	})
}

func (s *Service) buildUpstreamBody(safeReq []byte, parsed *ir.Request, ingress, egress ir.Dialect, cand routeCandidate) ([]byte, error) {
	var cachePrompt *bool
	var slotID *int
	if cand.laneCfg.Driver == "llamacpp" {
		cp := cand.laneCfg.CachePrompt
		cachePrompt = &cp
		if cand.laneCfg.SlotAffinity {
			id := ir.SlotAffinityID(parsed.SessionID, cand.laneCfg.SlotCount)
			slotID = &id
		}
	}
	if ingress == egress {
		// INV-1: lossless pass-through without round-tripping through Canonical IR.
		return dialect.PatchPassthroughJSON(safeReq, cand.model, cachePrompt, slotID)
	}
	clone := *parsed
	clone.Model = cand.model
	switch egress {
	case ir.DialectAnthropic:
		return dialect.EncodeAnthropicRequest(&clone)
	case ir.DialectOpenAIResponses:
		return dialect.EncodeOpenAIResponsesRequest(&clone)
	case ir.DialectGemini:
		return dialect.EncodeGeminiRequest(&clone)
	default:
		return dialect.EncodeOpenAIChatRequest(&clone, cachePrompt, slotID)
	}
}

func (s *Service) serveCassetteReplay(
	w http.ResponseWriter,
	c cassette.Cassette,
	ingress ir.Dialect,
	parsedReq *ir.Request,
	traceID, sessionID, callerTag, kvStatus string,
	redactionCount int64,
	scrubReqPreview []byte,
	started time.Time,
) {
	fsm := repair.NewFSM(repair.Options{
		MaxRepairBufferBytes: s.cfg.Guardrails.MaxRepairBufferBytes,
		TagLookaheadBytes:    s.cfg.Guardrails.TagLookaheadBytes,
		DeclaredTools:        parsedReq.Tools,
	})
	var thinking, text strings.Builder
	var calls []ir.ToolCall

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	anthEnc := dialect.NewAnthropicStreamEncoder("msg_"+traceID, c.Header.ModelServed)
	toolIdx := 0

	emit := func(ev ir.StreamEvent) {
		switch ev.Type {
		case ir.EventThinkingDelta:
			thinking.WriteString(ev.Text)
		case ir.EventTextDelta:
			text.WriteString(ev.Text)
		case ir.EventToolCall:
			if ev.ToolCall != nil {
				calls = append(calls, *ev.ToolCall)
			}
		}
		var out string
		if ingress == ir.DialectAnthropic {
			out = anthEnc.Encode(ev)
		} else {
			out = dialect.EncodeOpenAISSEChunk("chatcmpl-"+traceID, c.Header.ModelServed, ev, toolIdx)
			if ev.Type == ir.EventToolCall {
				toolIdx++
			}
		}
		if out != "" {
			_, _ = io.WriteString(w, out)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}

	eg := ir.Dialect(c.Header.EgressDialect)
	oaiParser := dialect.NewOpenAIStreamParser()
	for _, ch := range c.Chunks {
		data := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ch.Raw), "data: "))
		var evs []ir.StreamEvent
		if eg == ir.DialectAnthropic {
			evs, _ = dialect.ParseAnthropicSSEEvent("", data)
		} else {
			evs, _ = oaiParser.Feed(data)
		}
		for _, ev := range evs {
			if ev.Type == ir.EventTextDelta {
				for _, pe := range fsm.Feed(ev.Text) {
					emit(pe)
				}
			} else if ev.Type == ir.EventDone {
				for _, pe := range fsm.Flush() {
					emit(pe)
				}
				emit(ev)
			} else {
				emit(ev)
			}
		}
	}
	for _, ev := range oaiParser.Flush() {
		if ev.Type == ir.EventDone {
			for _, pe := range fsm.Flush() {
				emit(pe)
			}
		}
		emit(ev)
	}
	for _, pe := range fsm.Flush() {
		emit(pe)
	}
	if ingress == ir.DialectOpenAIChat {
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
	repairs := fsm.Repairs()
	repJSON, _ := json.Marshal(repairs)
	if len(repairs) == 0 {
		repJSON = []byte("[]")
	}
	rec := store.ProxyTraceRecord{
		TraceID:        traceID,
		SessionID:      sessionID,
		CallerTag:      callerTag,
		Mode:           "replay",
		IngressDialect: string(ingress),
		EgressDialect:  c.Header.EgressDialect,
		Lane:           "cassette",
		ModelRequested: parsedReq.Model,
		ModelServed:    c.Header.ModelServed,
		PrefixHash:     parsedReq.PrefixHash,
		KVPrefixStatus: kvStatus,
		StatusCode:     http.StatusOK,
		TTFTMS:         float64(time.Since(started).Microseconds()) / 1000.0,
		RepairsJSON:    string(repJSON),
		RedactionCount: redactionCount,
		CassetteSHA256: c.Header.CassetteSHA256,
		CreatedAtNS:    started.UnixNano(),
	}
	s.persistTrace(rec, repairs, "", "", string(scrubReqPreview), text.String(), &c)
}

func (s *Service) persistTrace(
	rec store.ProxyTraceRecord,
	repairs []string,
	rawPrev, repPrev, reqPrev, respPrev string,
	cass *cassette.Cassette,
) {
	if s.scanner != nil {
		if sb, _, err := s.scanner.ScrubBytes([]byte(rawPrev)); err == nil {
			rawPrev = string(sb)
		}
		if sb, _, err := s.scanner.ScrubBytes([]byte(repPrev)); err == nil {
			repPrev = string(sb)
		}
		if sb, _, err := s.scanner.ScrubBytes([]byte(reqPrev)); err == nil {
			reqPrev = string(sb)
		}
		if sb, _, err := s.scanner.ScrubBytes([]byte(respPrev)); err == nil {
			respPrev = string(sb)
		}
	}
	if s.store != nil {
		_ = s.store.RecordProxyTrace(context.Background(), rec)
	}
	if repairs == nil {
		repairs = []string{}
	}
	s.mu.Lock()
	s.details[rec.TraceID] = &TraceDetail{
		Trace:               rec,
		Repairs:             repairs,
		RawToolPreview:      rawPrev,
		RepairedToolPreview: repPrev,
		RequestPreview:      truncate(reqPrev, 8192),
		ResponsePreview:     truncate(respPrev, 8192),
		cassetteData:        cass,
	}
	s.order = append(s.order, rec.TraceID)
	if len(s.order) > s.maxRing {
		evict := s.order[0]
		s.order = s.order[1:]
		delete(s.details, evict)
	}
	s.mu.Unlock()

	s.publish("proxy.trace.done", rec.TraceID, rec.SessionID, "", map[string]any{
		"trace_id":         rec.TraceID,
		"caller_tag":       rec.CallerTag,
		"mode":             rec.Mode,
		"ingress_dialect":  rec.IngressDialect,
		"egress_dialect":   rec.EgressDialect,
		"lane":             rec.Lane,
		"model_served":     rec.ModelServed,
		"kv_prefix_status": rec.KVPrefixStatus,
		"ttft_ms":          rec.TTFTMS,
		"tokens_per_sec":   rec.TokensPerSec,
		"repairs":          repairs,
		"redaction_count":  rec.RedactionCount,
		"fallback_hops":    rec.FallbackHops,
		"cassette_sha256":  rec.CassetteSHA256,
		"created_at_ns":    rec.CreatedAtNS,
	})
}

func (s *Service) GetTraceDetail(ctx context.Context, traceID string) (TraceDetail, error) {
	s.mu.RLock()
	d, ok := s.details[traceID]
	s.mu.RUnlock()
	if ok {
		return *d, nil
	}
	if s.store == nil {
		return TraceDetail{}, store.ErrNotFound
	}
	rec, err := s.store.GetProxyTrace(ctx, traceID)
	if err != nil {
		return TraceDetail{}, err
	}
	var reps []string
	_ = json.Unmarshal([]byte(rec.RepairsJSON), &reps)
	if reps == nil {
		reps = []string{}
	}
	return TraceDetail{Trace: rec, Repairs: reps}, nil
}

func (s *Service) ListCassettes() ([]cassette.Summary, error) {
	return s.cassettes.List()
}

func (s *Service) SaveCassetteFromTrace(ctx context.Context, traceID string) (cassette.Summary, error) {
	s.mu.RLock()
	d, ok := s.details[traceID]
	s.mu.RUnlock()
	if !ok || d.cassetteData == nil {
		return cassette.Summary{}, store.ErrNotFound
	}
	sum, err := s.cassettes.Save(*d.cassetteData)
	if err != nil {
		return cassette.Summary{}, err
	}
	s.mu.Lock()
	if cur, exists := s.details[traceID]; exists {
		cur.Trace.CassetteSHA256 = sum.CassetteSHA256
	}
	s.mu.Unlock()
	if s.store != nil {
		_ = s.store.UpdateTraceCassette(ctx, traceID, sum.CassetteSHA256)
	}
	return sum, nil
}

func (s *Service) ReplayCassette(_ context.Context, sha, targetModel, mode string) (ReplayOutcome, error) {
	started := time.Now()
	c, err := s.cassettes.Load(sha)
	if err != nil {
		if errors.Is(err, cassette.ErrNotFound) {
			return ReplayOutcome{}, store.ErrNotFound
		}
		return ReplayOutcome{}, err
	}
	if mode == "" {
		mode = "replay"
	}
	if targetModel == "" {
		targetModel = c.Header.ModelServed
	}

	var parsedReq *ir.Request
	if ir.Dialect(c.Header.IngressDialect) == ir.DialectAnthropic {
		parsedReq, _ = dialect.ParseAnthropicRequest(c.Request.Body)
	} else {
		parsedReq, _ = dialect.ParseOpenAIChatRequest(c.Request.Body)
	}
	var tools []ir.ToolDef
	if parsedReq != nil {
		tools = parsedReq.Tools
	}
	fsm := repair.NewFSM(repair.Options{
		MaxRepairBufferBytes: s.cfg.Guardrails.MaxRepairBufferBytes,
		TagLookaheadBytes:    s.cfg.Guardrails.TagLookaheadBytes,
		DeclaredTools:        tools,
	})
	var thinking, text strings.Builder
	var calls []ir.ToolCall
	eg := ir.Dialect(c.Header.EgressDialect)
	oaiParser := dialect.NewOpenAIStreamParser()
	for _, ch := range c.Chunks {
		data := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ch.Raw), "data: "))
		var evs []ir.StreamEvent
		if eg == ir.DialectAnthropic {
			evs, _ = dialect.ParseAnthropicSSEEvent("", data)
		} else {
			evs, _ = oaiParser.Feed(data)
		}
		for _, ev := range evs {
			if ev.Type == ir.EventTextDelta {
				for _, pe := range fsm.Feed(ev.Text) {
					collectOutcome(pe, &thinking, &text, &calls)
				}
			} else {
				collectOutcome(ev, &thinking, &text, &calls)
			}
		}
	}
	for _, ev := range oaiParser.Flush() {
		if ev.Type == ir.EventDone {
			for _, pe := range fsm.Flush() {
				collectOutcome(pe, &thinking, &text, &calls)
			}
		}
		collectOutcome(ev, &thinking, &text, &calls)
	}
	for _, pe := range fsm.Flush() {
		collectOutcome(pe, &thinking, &text, &calls)
	}
	tcJSON, _ := json.Marshal(calls)
	if len(calls) == 0 {
		tcJSON = []byte("[]")
	}
	return ReplayOutcome{
		CassetteSHA256: sha,
		Mode:           mode,
		ModelServed:    targetModel,
		Repairs:        fsm.Repairs(),
		Thinking:       thinking.String(),
		ToolCallsJSON:  string(tcJSON),
		TextPreview:    truncate(text.String(), 4096),
		DurationMS:     float64(time.Since(started).Microseconds()) / 1000.0,
	}, nil
}

func collectOutcome(ev ir.StreamEvent, thinking, text *strings.Builder, calls *[]ir.ToolCall) {
	switch ev.Type {
	case ir.EventThinkingDelta:
		thinking.WriteString(ev.Text)
	case ir.EventTextDelta:
		text.WriteString(ev.Text)
	case ir.EventToolCall:
		if ev.ToolCall != nil {
			*calls = append(*calls, *ev.ToolCall)
		}
	}
}

func (s *Service) publish(topic, traceID, sessionID, runID string, payload map[string]any) {
	if s.pub != nil {
		s.pub.PublishEvent(topic, traceID, sessionID, runID, payload)
	}
}

func egressPath(d ir.Dialect, model string, stream bool) string {
	switch d {
	case ir.DialectAnthropic:
		return "/v1/messages"
	case ir.DialectOpenAIResponses:
		return "/v1/responses"
	case ir.DialectGemini:
		if stream {
			return "/v1beta/models/" + model + ":streamGenerateContent?alt=sse"
		}
		return "/v1beta/models/" + model + ":generateContent"
	default:
		return "/v1/chat/completions"
	}
}

func applyAuthHeader(req *http.Request, lane config.LaneConfig) {
	if lane.APIKeyEnv == "" {
		return
	}
	key := os.Getenv(lane.APIKeyEnv)
	if key == "" {
		return
	}
	if lane.Driver == "anthropic" {
		req.Header.Set("x-api-key", key)
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

func extractNonStreamResponse(raw []byte, d ir.Dialect) dialect.OpenAINonStreamResult {
	switch d {
	case ir.DialectAnthropic:
		return dialect.ExtractAnthropicNonStream(raw)
	case ir.DialectOpenAIResponses:
		return dialect.ExtractOpenAIResponsesNonStream(raw)
	case ir.DialectGemini:
		return dialect.ExtractGeminiNonStream(raw)
	default:
		return dialect.ExtractOpenAINonStream(raw)
	}
}

func formatRawToolCall(tc *ir.ToolCall) string {
	if tc == nil {
		return ""
	}
	b, err := json.Marshal(struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}{
		ID:        tc.ID,
		Name:      tc.Name,
		Arguments: string(tc.Arguments),
	})
	if err != nil {
		return fmt.Sprintf(`{"id":%q,"name":%q,"arguments":%q}`, tc.ID, tc.Name, string(tc.Arguments))
	}
	return string(b)
}

func appendUniqueTag(dst []string, tag string) []string {
	if tag == "" || slices.Contains(dst, tag) {
		return dst
	}
	return append(dst, tag)
}

func (s *Service) acquireAndPostRetry(
	ctx context.Context,
	origReq *http.Request,
	chosen routeCandidate,
	ingress, egress ir.Dialect,
	retryBody []byte,
	stream bool,
) (*http.Response, *scheduler.Lease, error) {
	s.mu.RLock()
	sched := s.scheduler
	s.mu.RUnlock()
	lease, acqErr := sched.Acquire(ctx, chosen.laneName, chosen.model)
	if acqErr != nil {
		return nil, nil, acqErr
	}
	endpoint := strings.TrimRight(chosen.laneCfg.BaseURL, "/") + egressPath(egress, chosen.model, stream)
	upReq, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(retryBody))
	if reqErr != nil {
		lease.Release(false)
		return nil, nil, reqErr
	}
	upReq.Header.Set("Content-Type", "application/json")
	applyAuthHeader(upReq, chosen.laneCfg)
	if origReq != nil && ingress == egress {
		if beta := origReq.Header.Get("anthropic-beta"); beta != "" {
			upReq.Header.Set("anthropic-beta", beta)
		}
		if ver := origReq.Header.Get("anthropic-version"); ver != "" {
			upReq.Header.Set("anthropic-version", ver)
		}
	}
	resp, doErr := s.httpClient.Do(upReq)
	if ctx.Err() != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		lease.Release(true)
		return nil, nil, ctx.Err()
	}
	if doErr != nil {
		lease.Release(false)
		return nil, nil, doErr
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		lease.Release(resp.StatusCode < 500)
		return nil, nil, fmt.Errorf("retry upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp, lease, nil
}

func writeDialectSSEError(w http.ResponseWriter, flusher http.Flusher, ingress ir.Dialect, code, msg string) {
	var payload []byte
	switch ingress {
	case ir.DialectAnthropic:
		payload, _ = json.Marshal(map[string]any{
			"type":  "error",
			"error": map[string]any{"type": code, "message": msg},
		})
		_, _ = io.WriteString(w, "event: error\ndata: "+string(payload)+"\n\n")
	case ir.DialectOpenAIResponses:
		payload, _ = json.Marshal(map[string]any{
			"type":    "error",
			"code":    code,
			"message": msg,
		})
		_, _ = io.WriteString(w, "event: error\ndata: "+string(payload)+"\n\n")
	case ir.DialectGemini:
		payload, _ = json.Marshal(map[string]any{
			"error": map[string]any{
				"code":    http.StatusBadGateway,
				"status":  "BAD_GATEWAY",
				"message": code + ": " + msg,
			},
		})
		_, _ = io.WriteString(w, "data: "+string(payload)+"\n\n")
	default:
		payload, _ = json.Marshal(map[string]any{
			"error": map[string]any{"type": code, "message": msg},
		})
		_, _ = io.WriteString(w, "data: "+string(payload)+"\n\ndata: [DONE]\n\n")
	}
	if flusher != nil {
		flusher.Flush()
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func newTraceID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "tr_" + hex.EncodeToString(b[:])
}

func parseDialectSSEEvents(egress ir.Dialect, eventName, data string, oaiParser *dialect.OpenAIStreamParser) []ir.StreamEvent {
	var evs []ir.StreamEvent
	switch egress {
	case ir.DialectAnthropic:
		evs, _ = dialect.ParseAnthropicSSEEvent(eventName, data)
	case ir.DialectOpenAIResponses:
		evs, _ = dialect.ParseOpenAIResponsesSSEEvent(eventName, data)
	case ir.DialectGemini:
		evs, _ = dialect.ParseGeminiSSEData(data)
	default:
		evs, _ = oaiParser.Feed(data)
	}
	return evs
}

func (s *Service) finalizeStreamMetrics(ctx context.Context, traceID, sessionID string, chosen routeCandidate, usage *ir.UsageMetrics, started time.Time) float64 {
	elapsedSec := time.Since(started).Seconds()
	tokPerSec := 0.0
	if usage.OutputTokens > 0 && elapsedSec > 0 {
		tokPerSec = float64(usage.OutputTokens) / elapsedSec
	}
	usage.EstimatedCostUSD = EstimateCostUSD(chosen.laneCfg.Driver, chosen.model, usage.InputTokens, usage.OutputTokens, usage.CachedInputTokens)
	s.recordBudget(ctx, traceID, sessionID, usage.InputTokens+usage.OutputTokens, usage.EstimatedCostUSD)
	return tokPerSec
}

func writeProxyError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"type": code, "message": msg},
	})
}
