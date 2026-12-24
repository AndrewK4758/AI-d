package aidclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Client is a lightweight Go SDK for the aid control plane (UDS or HTTP) and A2A Agent Card.
type Client struct {
	baseURL string
	http    *http.Client
}

func NewUnixClient(socketPath string) *Client {
	return &Client{
		baseURL: "http://unix",
		http: &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socketPath)
				},
			},
			Timeout: 30 * time.Second,
		},
	}
}

func NewHTTPClient(baseURL string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

type ContextDir struct {
	Path string `json:"path"`
	Mode string `json:"mode,omitempty"`
}

type StartRunRequest struct {
	SessionID     string       `json:"session_id,omitempty"`
	AgentName     string       `json:"agent_name,omitempty"`
	Prompt        string       `json:"prompt"`
	WorkspaceRoot string       `json:"workspace_root,omitempty"`
	ContextDirs   []ContextDir `json:"context_dirs,omitempty"`
	Model         string       `json:"model,omitempty"`
	PolicyProfile string       `json:"policy_profile,omitempty"`
}

type RunSummary struct {
	RunID         string `json:"run_id"`
	SessionID     string `json:"session_id"`
	Status        string `json:"status"`
	QueuePosition int64  `json:"queue_position,omitempty"`
	PolicyProfile string `json:"policy_profile,omitempty"`
	Model         string `json:"model"`
	CreatedAtNS   int64  `json:"created_at_ns"`
	FinishedAtNS  int64  `json:"finished_at_ns,omitempty"`
}

type SteerRunResponse struct {
	SteerID      string `json:"steer_id"`
	RunID        string `json:"run_id"`
	SessionID    string `json:"session_id"`
	Mode         string `json:"mode"`
	Applied      bool   `json:"applied"`
	PendingCount int64  `json:"pending_count"`
	CreatedAtNS  int64  `json:"created_at_ns"`
}

type SessionQueueResponse struct {
	SessionID   string       `json:"session_id"`
	ActiveRunID string       `json:"active_run_id,omitempty"`
	Queued      []RunSummary `json:"queued"`
}

type ClearQueueResponse struct {
	SessionID    string `json:"session_id"`
	ClearedCount int64  `json:"cleared_count"`
}

type RunDetail struct {
	RunID        string `json:"run_id"`
	SessionID    string `json:"session_id"`
	Status       string `json:"status"`
	Model        string `json:"model"`
	Prompt       string `json:"prompt"`
	ResponseText string `json:"response_text"`
	ThinkingText string `json:"thinking_text"`
	Error        string `json:"error,omitempty"`
	CreatedAtNS  int64  `json:"created_at_ns"`
	FinishedAtNS int64  `json:"finished_at_ns,omitempty"`
}

type RunEvalRequest struct {
	SuiteName string   `json:"suite_name"`
	SuitePath string   `json:"suite_path,omitempty"`
	Mode      string   `json:"mode,omitempty"`
	Models    []string `json:"models,omitempty"`
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, wantStatus int, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != wantStatus {
		return fmt.Errorf("%s %s returned HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *Client) Healthz(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.doJSON(ctx, http.MethodGet, "/healthz", nil, http.StatusOK, &out)
}

func (c *Client) StartRun(ctx context.Context, req StartRunRequest) (RunSummary, error) {
	var out RunSummary
	return out, c.doJSON(ctx, http.MethodPost, "/v1/runs", req, http.StatusCreated, &out)
}

func (c *Client) GetRun(ctx context.Context, runID string) (RunDetail, error) {
	var out RunDetail
	return out, c.doJSON(ctx, http.MethodGet, "/v1/runs/"+runID, nil, http.StatusOK, &out)
}

func (c *Client) CancelRun(ctx context.Context, runID string) (RunSummary, error) {
	var out RunSummary
	return out, c.doJSON(ctx, http.MethodPost, "/v1/runs/"+runID+"/cancel", nil, http.StatusOK, &out)
}

func (c *Client) SteerRun(ctx context.Context, runID, message, mode string) (SteerRunResponse, error) {
	var out SteerRunResponse
	body := map[string]string{"message": message}
	if mode != "" {
		body["mode"] = mode
	}
	return out, c.doJSON(ctx, http.MethodPost, "/v1/runs/"+runID+"/steer", body, http.StatusOK, &out)
}

func (c *Client) GetSessionQueue(ctx context.Context, sessionID string) (SessionQueueResponse, error) {
	var out SessionQueueResponse
	return out, c.doJSON(ctx, http.MethodGet, "/v1/sessions/"+sessionID+"/queue", nil, http.StatusOK, &out)
}

func (c *Client) ClearSessionQueue(ctx context.Context, sessionID string) (ClearQueueResponse, error) {
	var out ClearQueueResponse
	return out, c.doJSON(ctx, http.MethodDelete, "/v1/sessions/"+sessionID+"/queue", nil, http.StatusOK, &out)
}

func (c *Client) ListSessions(ctx context.Context) ([]map[string]any, error) {
	var wrap struct {
		Sessions []map[string]any `json:"sessions"`
	}
	return wrap.Sessions, c.doJSON(ctx, http.MethodGet, "/v1/sessions", nil, http.StatusOK, &wrap)
}

func (c *Client) ForkSession(ctx context.Context, sessionID, title string) (map[string]any, error) {
	var out map[string]any
	body := map[string]string{}
	if title != "" {
		body["title"] = title
	}
	return out, c.doJSON(ctx, http.MethodPost, "/v1/sessions/"+sessionID+"/fork", body, http.StatusCreated, &out)
}

func (c *Client) RunEval(ctx context.Context, req RunEvalRequest) (map[string]any, error) {
	var out map[string]any
	return out, c.doJSON(ctx, http.MethodPost, "/v1/evals/run", req, http.StatusCreated, &out)
}

func (c *Client) GetEval(ctx context.Context, evalRunID string) (map[string]any, error) {
	var out map[string]any
	return out, c.doJSON(ctx, http.MethodGet, "/v1/evals/"+evalRunID, nil, http.StatusOK, &out)
}

func (c *Client) FetchAgentCard(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.doJSON(ctx, http.MethodGet, "/.well-known/agent-card.json", nil, http.StatusOK, &out)
}
