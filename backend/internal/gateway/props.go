package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultContextWindow = 32768
	propsCacheTTL        = 60 * time.Second
)

type cachedProps struct {
	nCtx      int
	expiresAt time.Time
}

// ContextWindowFor discovers the effective n_ctx for a model or route alias.
// For llamacpp/llama-swap lanes, it probes GET /props (cached 60s), falling
// back to route max_context_tokens or 32768.
func (s *Service) ContextWindowFor(ctx context.Context, modelOrAlias string) int {
	cfg := s.configSnapshot()
	candidates, _ := s.resolveCandidatesFor(routeContext{
		RequestedModel:   modelOrAlias,
		IgnorePredicates: true,
	})
	var fallback int
	for _, rt := range cfg.Routes {
		if rt.Alias == modelOrAlias && rt.Match.MaxContextTokens > 0 {
			fallback = rt.Match.MaxContextTokens
			break
		}
	}
	if fallback <= 0 {
		fallback = defaultContextWindow
	}
	if len(candidates) == 0 {
		return fallback
	}
	primary := candidates[0]
	if primary.laneCfg.Driver != "llamacpp" || primary.laneCfg.BaseURL == "" {
		return fallback
	}

	cacheKey := primary.laneName + "/" + primary.model
	now := time.Now()
	s.mu.RLock()
	if cp, ok := s.propsCache[cacheKey]; ok && now.Before(cp.expiresAt) {
		s.mu.RUnlock()
		return cp.nCtx
	}
	s.mu.RUnlock()

	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	nCtx := s.probePropsNCtx(probeCtx, primary)
	if nCtx <= 0 {
		nCtx = s.probeModelsNCtx(probeCtx, primary)
	}
	if nCtx <= 0 {
		return fallback
	}
	s.mu.Lock()
	if s.propsCache == nil {
		s.propsCache = make(map[string]cachedProps)
	}
	s.propsCache[cacheKey] = cachedProps{nCtx: nCtx, expiresAt: now.Add(propsCacheTTL)}
	s.mu.Unlock()
	return nCtx
}

func (s *Service) probePropsNCtx(ctx context.Context, primary routeCandidate) int {
	url := strings.TrimRight(primary.laneCfg.BaseURL, "/") + "/props"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	applyAuthHeader(req, primary.laneCfg)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return 0
	}
	var payload struct {
		NCtx                      int `json:"n_ctx"`
		DefaultGenerationSettings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return 0
	}
	if payload.DefaultGenerationSettings.NCtx > 0 {
		return payload.DefaultGenerationSettings.NCtx
	}
	return payload.NCtx
}

// probeModelsNCtx inspects llama-swap's GET /v1/models without calling
// /upstream/<model>/props, which could trigger unloading/swapping a model.
func (s *Service) probeModelsNCtx(ctx context.Context, primary routeCandidate) int {
	url := strings.TrimRight(primary.laneCfg.BaseURL, "/") + "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	applyAuthHeader(req, primary.laneCfg)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0
	}
	var payload struct {
		Data []struct {
			ID            string `json:"id"`
			ContextWindow int    `json:"context_window"`
			ContextLength int    `json:"context_length"`
			Meta          struct {
				LlamaSwap struct {
					NCtx int `json:"n_ctx"`
				} `json:"llamaswap"`
			} `json:"meta"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return 0
	}
	for _, m := range payload.Data {
		if m.ID != primary.model {
			continue
		}
		if m.ContextWindow > 0 {
			return m.ContextWindow
		}
		if m.ContextLength > 0 {
			return m.ContextLength
		}
		if m.Meta.LlamaSwap.NCtx > 0 {
			return m.Meta.LlamaSwap.NCtx
		}
	}
	return 0
}
