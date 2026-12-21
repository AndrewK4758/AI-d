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
	candidates := s.resolveCandidates(modelOrAlias)
	var fallback int
	for _, rt := range s.cfg.Routes {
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
	url := strings.TrimRight(primary.laneCfg.BaseURL, "/") + "/props"
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
	if err != nil {
		return fallback
	}
	applyAuthHeader(req, primary.laneCfg)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fallback
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fallback
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return fallback
	}
	var payload struct {
		NCtx                      int `json:"n_ctx"`
		DefaultGenerationSettings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fallback
	}
	nCtx := payload.DefaultGenerationSettings.NCtx
	if nCtx <= 0 {
		nCtx = payload.NCtx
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
