package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type EmbedResult struct {
	Model   string      `json:"model"`
	Lane    string      `json:"lane"`
	Vectors [][]float32 `json:"vectors"`
}

// Embed scrubs inputs fail-closed and calls upstream POST /v1/embeddings
// through the lane scheduler and failover list.
func (s *Service) Embed(ctx context.Context, model string, inputs []string) (EmbedResult, error) {
	if len(inputs) == 0 {
		return EmbedResult{}, nil
	}
	if strings.TrimSpace(model) == "" {
		model = "embed-default"
	}
	safeInputs := make([]string, len(inputs))
	for i, txt := range inputs {
		if s.scanner != nil {
			sb, _, err := s.scanner.ScrubBytes([]byte(txt))
			if err != nil {
				return EmbedResult{}, fmt.Errorf("scrub embedding input (fail closed): %w", err)
			}
			safeInputs[i] = string(sb)
		} else {
			safeInputs[i] = txt
		}
	}

	totalBytes := 0
	for _, txt := range safeInputs {
		totalBytes += len(txt)
	}
	ctxTokens := totalBytes / 4
	if ctxTokens < 1 {
		ctxTokens = 1
	}
	candidates, err := s.resolveCandidatesFor(routeContext{
		RequestedModel: model,
		HasTools:       false,
		ContextTokens:  ctxTokens,
		Endpoint:       "/v1/embeddings",
	})
	if err != nil {
		return EmbedResult{}, err
	}
	if len(candidates) == 0 {
		return EmbedResult{}, fmt.Errorf("no route or lane for embeddings model %q", model)
	}

	var lastErr error
	for _, cand := range candidates {
		lease, err := s.scheduler.Acquire(ctx, cand.laneName, cand.model)
		if err != nil {
			lastErr = err
			continue
		}
		reqPayload, _ := json.Marshal(map[string]any{
			"model": cand.model,
			"input": safeInputs,
		})
		url := strings.TrimRight(cand.laneCfg.BaseURL, "/") + "/v1/embeddings"
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqPayload))
		if err != nil {
			lease.Release(false)
			lastErr = err
			continue
		}
		upReq.Header.Set("Content-Type", "application/json")
		applyAuthHeader(upReq, cand.laneCfg)
		resp, err := s.httpClient.Do(upReq)
		if err != nil {
			lease.Release(false)
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if resp.StatusCode >= 400 {
			lease.Release(resp.StatusCode < 500)
			lastErr = fmt.Errorf("embeddings status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			continue
		}
		var parsed struct {
			Model string `json:"model"`
			Data  []struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			lease.Release(false)
			lastErr = fmt.Errorf("parse embeddings response: %w", err)
			continue
		}
		lease.Release(true)
		vecs := make([][]float32, len(parsed.Data))
		for i, d := range parsed.Data {
			idx := d.Index
			if idx < 0 || idx >= len(vecs) {
				idx = i
			}
			vecs[idx] = d.Embedding
		}
		served := parsed.Model
		if served == "" {
			served = cand.model
		}
		return EmbedResult{Model: served, Lane: cand.laneName, Vectors: vecs}, nil
	}
	return EmbedResult{}, fmt.Errorf("all embedding lanes failed: %w", lastErr)
}

func (s *Service) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "read_body_error", err.Error())
		return
	}
	var in struct {
		Model string          `json:"model"`
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var inputs []string
	var single string
	if err := json.Unmarshal(in.Input, &single); err == nil {
		inputs = []string{single}
	} else if err := json.Unmarshal(in.Input, &inputs); err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_input", "input must be a string or array of strings")
		return
	}
	res, err := s.Embed(r.Context(), in.Model, inputs)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "embedding_failed", err.Error())
		return
	}
	data := make([]map[string]any, 0, len(res.Vectors))
	for i, v := range res.Vectors {
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": v})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"object": "list",
		"model":  res.Model,
		"data":   data,
	})
}

func (s *Service) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "read_body_error", err.Error())
		return
	}
	if !json.Valid(raw) {
		writeProxyError(w, http.StatusBadRequest, "invalid_json", "body must be valid JSON")
		return
	}
	// Deterministic ~4 chars/token estimate matching local token budgets.
	est := len(raw) / 4
	if est < 1 {
		est = 1
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"input_tokens": est})
}
