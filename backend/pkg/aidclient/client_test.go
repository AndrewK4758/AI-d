package aidclient_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ak/aid/backend/pkg/aidclient"
)

func TestHTTPClientContract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case "/v1/runs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"run_id":"run_1","session_id":"ses_1","status":"running","model":"aid/code","created_at_ns":1}`)
		case "/.well-known/agent-card.json":
			_, _ = io.WriteString(w, `{"name":"aid","capabilities":{"streaming":true}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := aidclient.NewHTTPClient(srv.URL)
	ctx := context.Background()
	h, err := c.Healthz(ctx)
	if err != nil || h["status"] != "ok" {
		t.Fatalf("Healthz: %+v err=%v", h, err)
	}
	rs, err := c.StartRun(ctx, aidclient.StartRunRequest{Prompt: "ping"})
	if err != nil || rs.RunID != "run_1" {
		t.Fatalf("StartRun: %+v err=%v", rs, err)
	}
	card, err := c.FetchAgentCard(ctx)
	if err != nil || card["name"] != "aid" {
		t.Fatalf("FetchAgentCard: %+v err=%v", card, err)
	}
}
