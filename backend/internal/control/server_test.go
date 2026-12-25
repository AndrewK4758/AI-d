package control_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/control"
	"github.com/ak/aid/backend/internal/control/controlapi"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "aid-t-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func unixHTTPClient(socketPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socketPath)
			},
		},
		Timeout: 5 * time.Second,
	}
}

func TestDaemonLockExclusivity(t *testing.T) {
	dir := shortTempDir(t)
	lockPath := filepath.Join(dir, "daemon.lock")

	f1, err := control.AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("first AcquireLock failed: %v", err)
	}
	defer func() { _ = f1.Close() }()

	f2, err := control.AcquireLock(lockPath)
	if !errors.Is(err, control.ErrAlreadyLocked) {
		if f2 != nil {
			_ = f2.Close()
		}
		t.Fatalf("second AcquireLock err = %v, want ErrAlreadyLocked", err)
	}
}

func TestControlServerOverUnixSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := shortTempDir(t)
	sockPath := filepath.Join(dir, "daemon.sock")
	dbPath := filepath.Join(dir, "state.db")

	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	ln, err := control.ListenUnix(sockPath)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("socket mode = %o, want 0600", perm)
	}

	broker := control.NewEventBroker(128)
	srv := control.NewServer(control.ServerConfig{
		ProxyListen:   "127.0.0.1:4000",
		ControlSocket: sockPath,
		Store:         db,
		Broker:        broker,
	})
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Shutdown(context.Background()) }()

	client := unixHTTPClient(sockPath)

	// 1. GET /healthz
	resp, err := client.Get("http://unix/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", resp.StatusCode)
	}
	var health controlapi.HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if health.Status != controlapi.Ok {
		t.Fatalf("health.Status = %q, want ok", health.Status)
	}
	if health.DbSchemaVersion != 2 {
		t.Fatalf("health.DbSchemaVersion = %d, want 2", health.DbSchemaVersion)
	}

	// 2. POST /v1/sessions (persisted in SQLite WAL and emits session.created event)
	title := "M0 Test Session"
	body, _ := json.Marshal(controlapi.CreateSessionRequest{
		AgentName:     "coder",
		WorkspaceRoot: dir,
		Title:         &title,
	})
	postResp, err := client.Post("http://unix/v1/sessions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /v1/sessions: %v", err)
	}
	defer func() { _ = postResp.Body.Close() }()
	if postResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/sessions status = %d, want 201", postResp.StatusCode)
	}
	var created controlapi.Session
	if err := json.NewDecoder(postResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode created session: %v", err)
	}

	// 3. GET /v1/sessions
	listResp, err := client.Get("http://unix/v1/sessions")
	if err != nil {
		t.Fatalf("GET /v1/sessions: %v", err)
	}
	defer func() { _ = listResp.Body.Close() }()
	var list controlapi.SessionListResponse
	if err := json.NewDecoder(listResp.Body).Decode(&list); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(list.Sessions) != 1 || list.Sessions[0].SessionId != created.SessionId {
		t.Fatalf("unexpected sessions list: %+v", list.Sessions)
	}

	// 4. GET /v1/events?after_seq=0 replays session.created AND streams live event
	sseCtx, sseCancel := context.WithTimeout(ctx, 3*time.Second)
	defer sseCancel()
	req, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, "http://unix/v1/events?after_seq=0", nil)
	sseClient := &http.Client{Transport: client.Transport}
	sseResp, err := sseClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/events: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/events status = %d, want 200", sseResp.StatusCode)
	}

	scanner := bufio.NewScanner(sseResp.Body)
	readEvent := func() control.Event {
		t.Helper()
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var ev control.Event
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
					t.Fatalf("decode SSE event %q: %v", line, err)
				}
				return ev
			}
		}
		t.Fatalf("SSE stream ended before event arrived: err=%v", scanner.Err())
		return control.Event{}
	}

	replayed := readEvent()
	if replayed.Seq != 1 || replayed.Topic != "session.created" || replayed.SessionID != created.SessionId {
		t.Fatalf("unexpected replayed event: %+v", replayed)
	}

	broker.Publish("lane.state_changed", "tr_1", "", "", map[string]any{"lane": "local-gpu", "state": "closed"})
	live := readEvent()
	if live.Seq != 2 || live.Topic != "lane.state_changed" {
		t.Fatalf("unexpected live event: %+v", live)
	}

	// 5. GET /v1/approvals returns empty slice when runtime is unattached
	aprResp, err := client.Get("http://unix/v1/approvals")
	if err != nil {
		t.Fatalf("GET /v1/approvals: %v", err)
	}
	defer func() { _ = aprResp.Body.Close() }()
	if aprResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/approvals status = %d, want 200", aprResp.StatusCode)
	}
	var aprList controlapi.ApprovalListResponse
	if err := json.NewDecoder(aprResp.Body).Decode(&aprList); err != nil {
		t.Fatalf("decode approvals: %v", err)
	}
	if len(aprList.Approvals) != 0 {
		t.Fatalf("expected 0 approvals, got %d", len(aprList.Approvals))
	}

	// 6. GET /v1/runs/missing returns 503 when runtime is unattached
	runResp, err := client.Get("http://unix/v1/runs/missing")
	if err != nil {
		t.Fatalf("GET /v1/runs/missing: %v", err)
	}
	defer func() { _ = runResp.Body.Close() }()
	if runResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /v1/runs/missing status = %d, want 503", runResp.StatusCode)
	}

	// 7. POST /v1/sessions/{id}/fork creates a child session linked to parent
	forkResp, err := client.Post("http://unix/v1/sessions/"+created.SessionId+"/fork", "application/json", strings.NewReader(`{"title":"Forked M3"}`))
	if err != nil {
		t.Fatalf("POST fork: %v", err)
	}
	defer func() { _ = forkResp.Body.Close() }()
	if forkResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST fork status = %d, want 201", forkResp.StatusCode)
	}
	var forked controlapi.Session
	if err := json.NewDecoder(forkResp.Body).Decode(&forked); err != nil {
		t.Fatalf("decode fork: %v", err)
	}
	if forked.ParentId == nil || *forked.ParentId != created.SessionId || forked.Title != "Forked M3" {
		t.Fatalf("unexpected forked session: %+v", forked)
	}

	// 8. GET /v1/budgets and GET /v1/approvals/audit return 200
	budResp, err := client.Get("http://unix/v1/budgets")
	if err != nil || budResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/budgets: resp=%v err=%v", budResp, err)
	}
	_ = budResp.Body.Close()
	audResp, err := client.Get("http://unix/v1/approvals/audit")
	if err != nil || audResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/approvals/audit: resp=%v err=%v", audResp, err)
	}
	_ = audResp.Body.Close()

	// 9. GET /v1/evals returns empty slice and GET /v1/evals/missing returns 503 when eval engine unattached
	evResp, err := client.Get("http://unix/v1/evals")
	if err != nil || evResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/evals: resp=%v err=%v", evResp, err)
	}
	_ = evResp.Body.Close()
	evMissing, err := client.Get("http://unix/v1/evals/missing")
	if err != nil || evMissing.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /v1/evals/missing: resp=%v err=%v", evMissing, err)
	}
	_ = evMissing.Body.Close()

	// 10. Queue and steer endpoints behave safely when runtime is unattached
	qResp, err := client.Get("http://unix/v1/sessions/ses_demo/queue")
	if err != nil || qResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/sessions/ses_demo/queue: resp=%v err=%v", qResp, err)
	}
	_ = qResp.Body.Close()
	delReq, _ := http.NewRequest(http.MethodDelete, "http://unix/v1/sessions/ses_demo/queue", nil)
	delResp, err := client.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /v1/sessions/ses_demo/queue: resp=%v err=%v", delResp, err)
	}
	_ = delResp.Body.Close()
	stResp, err := client.Post("http://unix/v1/runs/missing/steer", "application/json", strings.NewReader(`{"message":"focus","mode":"inject"}`))
	if err != nil || stResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("POST /v1/runs/missing/steer: resp=%v err=%v", stResp, err)
	}
	_ = stResp.Body.Close()

	// 11. GET /v1/sessions/{id}/snapshot returns hydrated shell or 404
	snapResp, err := client.Get("http://unix/v1/sessions/" + created.SessionId + "/snapshot")
	if err != nil || snapResp.StatusCode != http.StatusOK {
		t.Fatalf("GET snapshot: resp=%v err=%v", snapResp, err)
	}
	var snap controlapi.SessionSnapshotResponse
	if err := json.NewDecoder(snapResp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	_ = snapResp.Body.Close()
	if snap.Session.SessionId != created.SessionId || snap.Session.Status == nil || string(*snap.Session.Status) != "idle" {
		t.Fatalf("unexpected snapshot session: %+v", snap.Session)
	}
	if len(snap.Turns) != 0 || len(snap.Queued) != 0 || len(snap.PendingApprovals) != 0 {
		t.Fatalf("expected empty snapshot collections, got %+v", snap)
	}
	missSnap, err := client.Get("http://unix/v1/sessions/does_not_exist/snapshot")
	if err != nil || missSnap.StatusCode != http.StatusNotFound {
		t.Fatalf("GET missing snapshot: resp=%v err=%v", missSnap, err)
	}
	_ = missSnap.Body.Close()

	// 12. DELETE /v1/sessions/{id} removes parent session, preserves forked child, and returns 404 on repeat
	delParentReq, _ := http.NewRequest(http.MethodDelete, "http://unix/v1/sessions/"+created.SessionId, nil)
	delParentResp, err := client.Do(delParentReq)
	if err != nil || delParentResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE parent session: resp=%v err=%v", delParentResp, err)
	}
	var delOut controlapi.DeleteSessionResponse
	if err := json.NewDecoder(delParentResp.Body).Decode(&delOut); err != nil {
		t.Fatalf("decode delete response: %v", err)
	}
	_ = delParentResp.Body.Close()
	if delOut.SessionId != created.SessionId || !delOut.Deleted {
		t.Fatalf("unexpected delete response: %+v", delOut)
	}

	afterListResp, err := client.Get("http://unix/v1/sessions")
	if err != nil || afterListResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/sessions after delete: resp=%v err=%v", afterListResp, err)
	}
	var afterList controlapi.SessionListResponse
	if err := json.NewDecoder(afterListResp.Body).Decode(&afterList); err != nil {
		t.Fatalf("decode sessions after delete: %v", err)
	}
	_ = afterListResp.Body.Close()
	foundParent := false
	foundChild := false
	for _, s := range afterList.Sessions {
		if s.SessionId == created.SessionId {
			foundParent = true
		}
		if s.SessionId == forked.SessionId {
			foundChild = true
		}
	}
	if foundParent {
		t.Fatalf("expected parent session %s to be deleted", created.SessionId)
	}
	if !foundChild {
		t.Fatalf("expected forked child session %s to be preserved", forked.SessionId)
	}

	delAgainReq, _ := http.NewRequest(http.MethodDelete, "http://unix/v1/sessions/"+created.SessionId, nil)
	delAgainResp, err := client.Do(delAgainReq)
	if err != nil || delAgainResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on repeat DELETE, got resp=%v err=%v", delAgainResp, err)
	}
	_ = delAgainResp.Body.Close()

	// 13. PATCH /v1/sessions/{id} renames explicitly, supports auto_generate, rejects empty (400), and returns 404 on missing
	patchReq, _ := http.NewRequest(http.MethodPatch, "http://unix/v1/sessions/"+forked.SessionId, strings.NewReader(`{"title":"Custom Name"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp, err := client.Do(patchReq)
	if err != nil || patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH explicit title: resp=%v err=%v", patchResp, err)
	}
	var patched controlapi.Session
	if err := json.NewDecoder(patchResp.Body).Decode(&patched); err != nil {
		t.Fatalf("decode patched session: %v", err)
	}
	_ = patchResp.Body.Close()
	if patched.Title != "Custom Name" {
		t.Fatalf("PATCH title = %q, want Custom Name", patched.Title)
	}

	autoReq, _ := http.NewRequest(http.MethodPatch, "http://unix/v1/sessions/"+forked.SessionId, strings.NewReader(`{"auto_generate":true}`))
	autoReq.Header.Set("Content-Type", "application/json")
	autoResp, err := client.Do(autoReq)
	if err != nil || autoResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH auto_generate: resp=%v err=%v", autoResp, err)
	}
	var autoOut controlapi.Session
	if err := json.NewDecoder(autoResp.Body).Decode(&autoOut); err != nil {
		t.Fatalf("decode auto session: %v", err)
	}
	_ = autoResp.Body.Close()
	if strings.TrimSpace(autoOut.Title) == "" {
		t.Fatalf("expected non-empty auto-generated title, got %+v", autoOut)
	}

	badReq, _ := http.NewRequest(http.MethodPatch, "http://unix/v1/sessions/"+forked.SessionId, strings.NewReader(`{"title":"   "}`))
	badReq.Header.Set("Content-Type", "application/json")
	badResp, err := client.Do(badReq)
	if err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for blank title without auto_generate, got resp=%v err=%v", badResp, err)
	}
	_ = badResp.Body.Close()

	missReq, _ := http.NewRequest(http.MethodPatch, "http://unix/v1/sessions/missing_ses_patch", strings.NewReader(`{"title":"Nope"}`))
	missReq.Header.Set("Content-Type", "application/json")
	missResp, err := client.Do(missReq)
	if err != nil || missResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing session PATCH, got resp=%v err=%v", missResp, err)
	}
	_ = missResp.Body.Close()

	// 14. POST /v1/sessions/{id}/compact returns 503 when runtime is unattached
	cmpResp, err := client.Post("http://unix/v1/sessions/"+forked.SessionId+"/compact", "application/json", strings.NewReader(`{}`))
	if err != nil || cmpResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for compact without runtime, got resp=%v err=%v", cmpResp, err)
	}
	_ = cmpResp.Body.Close()
}

func TestControlServerGenerationValidationAndCompact(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := shortTempDir(t)
	sockPath := filepath.Join(dir, "daemon.sock")
	dbPath := filepath.Join(dir, "state.db")

	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:                 cfg,
		Store:                  db,
		ArtifactsDir:           filepath.Join(dir, "artifacts"),
		CompactionNCtxOverride: 8192,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ln, err := control.ListenUnix(sockPath)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	srv := control.NewServer(control.ServerConfig{
		ControlSocket: sockPath,
		Store:         db,
		Runtime:       mgr,
	})
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Shutdown(context.Background()) }()

	client := unixHTTPClient(sockPath)

	badPayloads := []string{
		`{"prompt":"hi","generation":{"temperature":2.5}}`,
		`{"prompt":"hi","generation":{"top_p":0}}`,
		`{"prompt":"hi","generation":{"top_k":-1}}`,
		`{"prompt":"hi","generation":{"min_p":1.2}}`,
		`{"prompt":"hi","generation":{"repeat_penalty":0}}`,
		`{"prompt":"hi","generation":{"compact_threshold":0.99}}`,
		`{"prompt":"hi","generation":{"max_tokens":0}}`,
	}
	for _, p := range badPayloads {
		resp, err := client.Post("http://unix/v1/runs", "application/json", strings.NewReader(p))
		if err != nil {
			t.Fatalf("POST /v1/runs %s: %v", p, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST /v1/runs %s status = %d, want 400", p, resp.StatusCode)
		}
	}

	// Missing session compact -> 404.
	missResp, err := client.Post("http://unix/v1/sessions/no_such_session/compact", "application/json", strings.NewReader(`{}`))
	if err != nil || missResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on missing session compact, got resp=%v err=%v", missResp, err)
	}
	_ = missResp.Body.Close()
}

func TestControlServerConfigMCPAndJetBrains(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := shortTempDir(t)
	sockPath := filepath.Join(dir, "daemon.sock")
	dbPath := filepath.Join(dir, "state.db")
	cfgPath := filepath.Join(dir, "config.yaml")

	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: filepath.Join(dir, "artifacts"),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ln, err := control.ListenUnix(sockPath)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	srv := control.NewServer(control.ServerConfig{
		ControlSocket: sockPath,
		Config:        cfg,
		ConfigPath:    cfgPath,
		Store:         db,
		Runtime:       mgr,
	})
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Shutdown(context.Background()) }()

	client := unixHTTPClient(sockPath)

	// 1. Real loopback Streamable HTTP MCP mock server
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "jb-mock", Version: "1.2.3"}, nil)
	type emptyArgs struct{}
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "inspect_file", Description: "Inspect file"}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
	})
	httpMCP := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server { return mcpSrv }, nil))
	defer httpMCP.Close()

	// 2. POST /v1/mcp/servers persists secret masked in GET response, preserves secret on update
	upsertBody := `{"name":"docs","transport":"streamable_http","url":"` + httpMCP.URL + `","headers":{"Authorization":"Bearer TOPSECRET"},"tool_policy":"ask_user"}`
	upResp, err := client.Post("http://unix/v1/mcp/servers", "application/json", strings.NewReader(upsertBody))
	if err != nil || upResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/mcp/servers: resp=%v err=%v", upResp, err)
	}
	var upSpec controlapi.MCPServerSpec
	_ = json.NewDecoder(upResp.Body).Decode(&upSpec)
	_ = upResp.Body.Close()
	if upSpec.Headers == nil || (*upSpec.Headers)["Authorization"] != "***" {
		t.Fatalf("expected masked Authorization header, got %+v", upSpec.Headers)
	}

	// Send masked value back -> server keeps original secret on disk
	updBody := `{"name":"docs","transport":"streamable_http","url":"` + httpMCP.URL + `","headers":{"Authorization":"***"},"tool_policy":"allow"}`
	upResp2, err := client.Post("http://unix/v1/mcp/servers", "application/json", strings.NewReader(updBody))
	if err != nil || upResp2.StatusCode != http.StatusOK {
		t.Fatalf("POST update /v1/mcp/servers: resp=%v err=%v", upResp2, err)
	}
	_ = upResp2.Body.Close()
	savedCfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load saved: %v", err)
	}
	if len(savedCfg.MCPServers) != 1 || savedCfg.MCPServers[0].Headers["Authorization"] != "Bearer TOPSECRET" || savedCfg.MCPServers[0].ToolPolicy != "allow" {
		t.Fatalf("unexpected persisted MCP server config: %+v", savedCfg.MCPServers)
	}

	// 3. POST /v1/mcp/servers/docs/test succeeds against real Streamable HTTP MCP server
	testResp, err := client.Post("http://unix/v1/mcp/servers/docs/test", "application/json", strings.NewReader(`{}`))
	if err != nil || testResp.StatusCode != http.StatusOK {
		t.Fatalf("POST test docs: resp=%v err=%v", testResp, err)
	}
	var probe controlapi.MCPProbeResult
	_ = json.NewDecoder(testResp.Body).Decode(&probe)
	_ = testResp.Body.Close()
	if !probe.Connected || probe.ToolCount != 1 {
		t.Fatalf("unexpected probe: %+v", probe)
	}

	// 4. POST /v1/mcp/jetbrains/connect connects and probes mock IDE URL
	jbResp, err := client.Post("http://unix/v1/mcp/jetbrains/connect", "application/json", strings.NewReader(`{"ide":"intellij","url":"`+httpMCP.URL+`"}`))
	if err != nil || jbResp.StatusCode != http.StatusOK {
		t.Fatalf("POST jetbrains connect: resp=%v err=%v", jbResp, err)
	}
	var jbOut controlapi.ConnectJetBrainsResponse
	_ = json.NewDecoder(jbResp.Body).Decode(&jbOut)
	_ = jbResp.Body.Close()
	if jbOut.Server.Name != "jetbrains_intellij" || !jbOut.Probe.Connected {
		t.Fatalf("unexpected jetbrains connect response: %+v", jbOut)
	}

	// 5. PUT /v1/config validates (400) and persists valid changes
	badPut, _ := http.NewRequest(http.MethodPut, "http://unix/v1/config", strings.NewReader(`{"guardrails":{"secret_mode":"yolo","reversible_memory_map":true,"max_repair_buffer_bytes":1024,"tag_lookahead_bytes":16,"retry_on_malformed_tool":true}}`))
	badPut.Header.Set("Content-Type", "application/json")
	badResp, err := client.Do(badPut)
	if err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid PUT /v1/config, got resp=%v err=%v", badResp, err)
	}
	_ = badResp.Body.Close()

	goodPut, _ := http.NewRequest(http.MethodPut, "http://unix/v1/config", strings.NewReader(`{"guardrails":{"secret_mode":"block","reversible_memory_map":false,"max_repair_buffer_bytes":131072,"tag_lookahead_bytes":16,"retry_on_malformed_tool":false},"budgets":{"per_session_usd":3.5,"daily_usd":20,"monthly_usd":150,"per_session_max_tokens":100000,"on_exceed":"warn"}}`))
	goodPut.Header.Set("Content-Type", "application/json")
	goodResp, err := client.Do(goodPut)
	if err != nil || goodResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid PUT /v1/config, got resp=%v err=%v", goodResp, err)
	}
	var cfgOut controlapi.ConfigResponse
	_ = json.NewDecoder(goodResp.Body).Decode(&cfgOut)
	_ = goodResp.Body.Close()
	if cfgOut.Guardrails.SecretMode != "block" || cfgOut.Budgets.DailyUsd != 20 || len(cfgOut.McpServers) != 2 {
		t.Fatalf("unexpected ConfigResponse: %+v", cfgOut)
	}

	// 6. DELETE /v1/mcp/servers/docs removes it and returns 404 on repeat
	delReq, _ := http.NewRequest(http.MethodDelete, "http://unix/v1/mcp/servers/docs", nil)
	delResp, err := client.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE docs: resp=%v err=%v", delResp, err)
	}
	_ = delResp.Body.Close()
	delAgain, _ := http.NewRequest(http.MethodDelete, "http://unix/v1/mcp/servers/docs", nil)
	delAgainResp, err := client.Do(delAgain)
	if err != nil || delAgainResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing server, got resp=%v err=%v", delAgainResp, err)
	}
	_ = delAgainResp.Body.Close()
}

func TestControlServerWorkspaceAndContextDirs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := shortTempDir(t)
	ws1 := t.TempDir()
	ws2 := t.TempDir()
	extraRW := t.TempDir()
	extraRO := t.TempDir()
	sockPath := filepath.Join(dir, "daemon.sock")
	dbPath := filepath.Join(dir, "state.db")
	cfgPath := filepath.Join(dir, "config.yaml")

	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: filepath.Join(dir, "artifacts"),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ln, err := control.ListenUnix(sockPath)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	srv := control.NewServer(control.ServerConfig{
		ControlSocket: sockPath,
		Config:        cfg,
		ConfigPath:    cfgPath,
		Store:         db,
		Runtime:       mgr,
	})
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Shutdown(context.Background()) }()

	client := unixHTTPClient(sockPath)

	// 1. POST /v1/sessions with context_dirs persists them.
	createBody, _ := json.Marshal(map[string]any{
		"agent_name":     "coder",
		"workspace_root": ws1,
		"context_dirs": []map[string]string{
			{"path": extraRW, "mode": "rw"},
			{"path": extraRO, "mode": "ro"},
		},
	})
	cResp, err := client.Post("http://unix/v1/sessions", "application/json", bytes.NewReader(createBody))
	if err != nil || cResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/sessions: resp=%v err=%v", cResp, err)
	}
	var created controlapi.Session
	_ = json.NewDecoder(cResp.Body).Decode(&created)
	_ = cResp.Body.Close()
	if created.ContextDirs == nil || len(*created.ContextDirs) != 2 {
		t.Fatalf("expected 2 context_dirs on created session, got %+v", created.ContextDirs)
	}

	// 2. PATCH /v1/sessions/{id} updates workspace_root & context_dirs and rejects '/' or missing dir.
	patchBadRoot, _ := http.NewRequest(http.MethodPatch, "http://unix/v1/sessions/"+created.SessionId, strings.NewReader(`{"workspace_root":"/"}`))
	patchBadRoot.Header.Set("Content-Type", "application/json")
	brResp, err := client.Do(patchBadRoot)
	if err != nil || brResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for workspace_root '/', got resp=%v err=%v", brResp, err)
	}
	_ = brResp.Body.Close()

	patchMiss, _ := http.NewRequest(http.MethodPatch, "http://unix/v1/sessions/"+created.SessionId, strings.NewReader(`{"context_dirs":[{"path":"/definitely/missing/aid-dir-xyz","mode":"ro"}]}`))
	patchMiss.Header.Set("Content-Type", "application/json")
	msResp, err := client.Do(patchMiss)
	if err != nil || msResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing context dir, got resp=%v err=%v", msResp, err)
	}
	_ = msResp.Body.Close()

	patchOKBody, _ := json.Marshal(map[string]any{
		"workspace_root": ws2,
		"context_dirs":   []map[string]string{{"path": extraRO, "mode": "ro"}},
	})
	patchOK, _ := http.NewRequest(http.MethodPatch, "http://unix/v1/sessions/"+created.SessionId, bytes.NewReader(patchOKBody))
	patchOK.Header.Set("Content-Type", "application/json")
	okResp, err := client.Do(patchOK)
	if err != nil || okResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH workspace/context_dirs: resp=%v err=%v", okResp, err)
	}
	var updated controlapi.Session
	_ = json.NewDecoder(okResp.Body).Decode(&updated)
	_ = okResp.Body.Close()
	if updated.WorkspaceRoot != ws2 || updated.ContextDirs == nil || len(*updated.ContextDirs) != 1 || (*updated.ContextDirs)[0].Path != extraRO {
		t.Fatalf("unexpected updated session: %+v", updated)
	}

	// 3. PUT /v1/config sets sandbox.extra_dirs, and preserves them when omitted in subsequent PUT.
	putDirsBody, _ := json.Marshal(map[string]any{
		"sandbox": map[string]any{
			"mode":          "policy-only",
			"bwrap_path":    "/usr/bin/bwrap",
			"allow_network": false,
			"extra_dirs":    []map[string]string{{"path": extraRW, "mode": "rw"}},
		},
	})
	putDirs, _ := http.NewRequest(http.MethodPut, "http://unix/v1/config", bytes.NewReader(putDirsBody))
	putDirs.Header.Set("Content-Type", "application/json")
	pdResp, err := client.Do(putDirs)
	if err != nil || pdResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /v1/config extra_dirs: resp=%v err=%v", pdResp, err)
	}
	var cfg1 controlapi.ConfigResponse
	_ = json.NewDecoder(pdResp.Body).Decode(&cfg1)
	_ = pdResp.Body.Close()
	if cfg1.Sandbox.ExtraDirs == nil || len(*cfg1.Sandbox.ExtraDirs) != 1 || (*cfg1.Sandbox.ExtraDirs)[0].Path != extraRW {
		t.Fatalf("expected extra_dirs saved, got %+v", cfg1.Sandbox.ExtraDirs)
	}

	putOmit, _ := http.NewRequest(http.MethodPut, "http://unix/v1/config", strings.NewReader(`{"sandbox":{"mode":"policy-only","bwrap_path":"/usr/bin/bwrap","allow_network":true}}`))
	putOmit.Header.Set("Content-Type", "application/json")
	poResp, err := client.Do(putOmit)
	if err != nil || poResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /v1/config omit extra_dirs: resp=%v err=%v", poResp, err)
	}
	var cfg2 controlapi.ConfigResponse
	_ = json.NewDecoder(poResp.Body).Decode(&cfg2)
	_ = poResp.Body.Close()
	if cfg2.Sandbox.ExtraDirs == nil || len(*cfg2.Sandbox.ExtraDirs) != 1 || !cfg2.Sandbox.AllowNetwork {
		t.Fatalf("expected extra_dirs preserved when omitted, got %+v", cfg2.Sandbox)
	}
}

func TestControlTCPBearerAuthAndUDSUnaffected(t *testing.T) {
	dir := shortTempDir(t)
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfgPath := filepath.Join(dir, "config.yaml")
	persisted := config.DefaultConfig()
	persisted.Server.ProxyListen = "127.0.0.1:4000"
	persisted.Server.ControlTCP = ""
	if err := config.Save(cfgPath, persisted); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
	persistedServer := persisted.Server

	runtimeCfg := persisted
	runtimeCfg.Server.ControlTCP = "127.0.0.1:0"
	runtimeCfg.Server.ControlTCPToken = "super-secret-tcp-token-xyz"

	srv := control.NewServer(control.ServerConfig{
		ProxyListen:           "127.0.0.1:4000",
		ControlSocket:         filepath.Join(dir, "daemon.sock"),
		Config:                runtimeCfg,
		PersistedServerConfig: &persistedServer,
		ConfigPath:            cfgPath,
		Store:                 db,
		Broker:                control.NewEventBroker(32),
	})

	for _, badTok := range []string{"", "   ", "has space", "has\ttab", "has\nnewline"} {
		if _, err := srv.TCPHandler(badTok); err == nil {
			t.Fatalf("TCPHandler(%q) expected error, got nil", badTok)
		}
		if _, err := control.RequireBearerToken(badTok, http.NotFoundHandler()); err == nil {
			t.Fatalf("RequireBearerToken(%q) expected error, got nil", badTok)
		}
	}

	const validToken = "super-secret-tcp-token-xyz"
	tcpHandler, err := srv.TCPHandler(validToken)
	if err != nil {
		t.Fatalf("TCPHandler valid token: %v", err)
	}
	tcpSrv := httptest.NewServer(tcpHandler)
	defer tcpSrv.Close()

	// Unauthenticated TCP requests must return 401 with WWW-Authenticate header.
	authCases := []struct {
		name   string
		path   string
		header string
	}{
		{"missing header healthz", "/healthz", ""},
		{"missing header sessions", "/v1/sessions", ""},
		{"missing header events", "/v1/events", ""},
		{"wrong scheme", "/healthz", "Basic " + validToken},
		{"empty bearer", "/healthz", "Bearer "},
		{"wrong token", "/healthz", "Bearer wrong-token"},
		{"query param rejected", "/healthz?token=" + validToken, ""},
	}
	for _, tc := range authCases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, tcpSrv.URL+tc.path, nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", resp.StatusCode)
			}
			if wa := resp.Header.Get("WWW-Authenticate"); !strings.Contains(wa, "Bearer") {
				t.Fatalf("WWW-Authenticate = %q, want Bearer realm", wa)
			}
		})
	}

	// Valid bearer token (case-insensitive scheme) succeeds on /healthz, /v1/sessions, and /v1/events.
	for _, tc := range []struct {
		path   string
		scheme string
	}{
		{"/healthz", "Bearer"},
		{"/v1/sessions", "bearer"},
	} {
		req, _ := http.NewRequest(http.MethodGet, tcpSrv.URL+tc.path, nil)
		req.Header.Set("Authorization", tc.scheme+" "+validToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("auth GET %s: %v", tc.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("auth GET %s status = %d, want 200", tc.path, resp.StatusCode)
		}
	}

	evCtx, evCancel := context.WithCancel(context.Background())
	evReq, _ := http.NewRequestWithContext(evCtx, http.MethodGet, tcpSrv.URL+"/v1/events", nil)
	evReq.Header.Set("Authorization", "Bearer "+validToken)
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		evCancel()
		t.Fatalf("auth GET /v1/events: %v", err)
	}
	if evResp.StatusCode != http.StatusOK || !strings.HasPrefix(evResp.Header.Get("Content-Type"), "text/event-stream") {
		evCancel()
		_ = evResp.Body.Close()
		t.Fatalf("auth GET /v1/events got status=%d ct=%q", evResp.StatusCode, evResp.Header.Get("Content-Type"))
	}
	evCancel()
	_ = evResp.Body.Close()

	// GET /v1/config must never leak ControlTCPToken, and PUT /v1/config must not persist transient CLI ControlTCP.
	cfgReq, _ := http.NewRequest(http.MethodGet, tcpSrv.URL+"/v1/config", nil)
	cfgReq.Header.Set("Authorization", "Bearer "+validToken)
	cfgResp, err := http.DefaultClient.Do(cfgReq)
	if err != nil {
		t.Fatalf("GET /v1/config: %v", err)
	}
	var rawCfgBuf bytes.Buffer
	_, _ = rawCfgBuf.ReadFrom(cfgResp.Body)
	_ = cfgResp.Body.Close()
	if strings.Contains(rawCfgBuf.String(), validToken) {
		t.Fatalf("GET /v1/config leaked control_tcp_token")
	}

	putReq, _ := http.NewRequest(http.MethodPut, tcpSrv.URL+"/v1/config", strings.NewReader(`{"guardrails":{"secret_mode":"redact","reversible_memory_map":true,"max_repair_buffer_bytes":262144,"tag_lookahead_bytes":32,"retry_on_malformed_tool":false}}`))
	putReq.Header.Set("Authorization", "Bearer "+validToken)
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /v1/config: resp=%v err=%v", putResp, err)
	}
	_ = putResp.Body.Close()
	savedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile config: %v", err)
	}
	savedText := string(savedBytes)
	if strings.Contains(savedText, validToken) || strings.Contains(savedText, "control_tcp: 127.0.0.1:0") {
		t.Fatalf("PUT /v1/config persisted transient CLI control_tcp or token:\n%s", savedText)
	}

	// UDS listener remains unaffected (no Authorization header needed).
	sockPath := filepath.Join(dir, "daemon.sock")
	ln, err := control.ListenUnix(sockPath)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	udsSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = udsSrv.Serve(ln) }()
	defer func() { _ = udsSrv.Close() }()

	udsClient := unixHTTPClient(sockPath)
	udsResp, err := udsClient.Get("http://unix/healthz")
	if err != nil {
		t.Fatalf("UDS GET /healthz: %v", err)
	}
	_ = udsResp.Body.Close()
	if udsResp.StatusCode != http.StatusOK {
		t.Fatalf("UDS GET /healthz status = %d, want 200", udsResp.StatusCode)
	}
}
