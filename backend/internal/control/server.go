package control

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/control/controlapi"
	"github.com/ak/aid/backend/internal/eval"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store"
)

const Version = "0.2.1"

type ServerConfig struct {
	ProxyListen           string
	ControlSocket         string
	Version               string
	Config                config.Config
	PersistedServerConfig *config.ServerConfig
	ConfigPath            string
	Store                 store.Store
	Broker                *EventBroker
	Gateway               *gateway.Service
	Runtime               *runtime.Manager
	Eval                  *eval.Engine
	A2AHandler            http.Handler
}

type Server struct {
	cfg                ServerConfig
	startedAt          time.Time
	cfgMu              sync.Mutex
	liveCfg            config.Config
	persistedServerCfg config.ServerConfig
	wsMu               sync.Mutex
	wsConns            map[*wsConn]struct{}
}

var _ controlapi.ServerInterface = (*Server)(nil)

func NewServer(cfg ServerConfig) *Server {
	if cfg.Version == "" {
		cfg.Version = Version
	}
	if cfg.ProxyListen == "" {
		cfg.ProxyListen = "127.0.0.1:4000"
	}
	if cfg.Broker == nil {
		cfg.Broker = NewEventBroker(1024)
	}
	liveCfg := cfg.Config
	if len(liveCfg.Lanes) == 0 && liveCfg.Server.ProxyListen == "" && liveCfg.Guardrails.SecretMode == "" {
		liveCfg = config.DefaultConfig()
		liveCfg.Server.ProxyListen = cfg.ProxyListen
	}
	persistedServerCfg := liveCfg.Server
	if cfg.PersistedServerConfig != nil {
		persistedServerCfg = *cfg.PersistedServerConfig
	}
	return &Server{
		cfg:                cfg,
		startedAt:          time.Now(),
		liveCfg:            liveCfg,
		persistedServerCfg: persistedServerCfg,
		wsConns:            make(map[*wsConn]struct{}),
	}
}

// RequireBearerToken enforces constant-time Bearer token authentication on next.
// Fails loud if token is empty, contains whitespace, or next is nil.
func RequireBearerToken(token string, next http.Handler) (http.Handler, error) {
	if token == "" || strings.IndexFunc(token, unicode.IsSpace) >= 0 {
		return nil, errors.New("bearer token must be non-empty and contain no whitespace")
	}
	if next == nil {
		return nil, errors.New("handler is required")
	}
	expected := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vals := r.Header.Values("Authorization")
		if len(vals) != 1 {
			writeUnauthorized(w)
			return
		}
		scheme, presented, ok := strings.Cut(vals[0], " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || presented == "" || strings.IndexFunc(presented, unicode.IsSpace) >= 0 {
			writeUnauthorized(w)
			return
		}
		if subtle.ConstantTimeCompare([]byte(presented), expected) != 1 {
			writeUnauthorized(w)
			return
		}
		next.ServeHTTP(w, r)
	}), nil
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="aid"`)
	writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
}

// TCPHandler returns the control-plane handler wrapped with mandatory
// constant-time bearer-token authentication for TCP listeners.
func (s *Server) TCPHandler(token string) (http.Handler, error) {
	return RequireBearerToken(token, s.Handler())
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	controlapi.HandlerFromMux(s, mux)
	mux.HandleFunc("GET /v1/events", s.handleEvents)
	if s.cfg.A2AHandler != nil {
		mux.Handle("/.well-known/agent-card.json", s.cfg.A2AHandler)
		mux.Handle("/a2a", s.cfg.A2AHandler)
	}
	return mux
}

func (s *Server) GetHealthz(w http.ResponseWriter, r *http.Request) {
	status := controlapi.Ok
	schemaVer, err := s.cfg.Store.SchemaVersion(r.Context())
	if err != nil {
		status = controlapi.Degraded
		schemaVer = 0
	}

	resp := controlapi.HealthResponse{
		Status:          status,
		Version:         s.cfg.Version,
		Pid:             int64(os.Getpid()),
		UptimeMs:        time.Since(s.startedAt).Milliseconds(),
		DbSchemaVersion: schemaVer,
		ProxyListen:     s.cfg.ProxyListen,
		ControlSocket:   s.cfg.ControlSocket,
		Lanes:           s.currentLanes(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) ListSessions(w http.ResponseWriter, r *http.Request) {
	recs, err := s.cfg.Store.ListSessions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	out := make([]controlapi.Session, 0, len(recs))
	for _, rec := range recs {
		out = append(out, s.enrichSessionAPI(r.Context(), rec))
	}
	writeJSON(w, http.StatusOK, controlapi.SessionListResponse{Sessions: out})
}

func apiContextDirsToStore(in *[]controlapi.ContextDir) (*[]store.ContextDir, error) {
	if in == nil {
		return nil, nil
	}
	raw := make([]store.ContextDir, 0, len(*in))
	for _, d := range *in {
		mode := ""
		if d.Mode != nil {
			mode = string(*d.Mode)
		}
		raw = append(raw, store.ContextDir{Path: d.Path, Mode: mode})
	}
	validated, err := runtime.ValidateAndNormalizeContextDirs(raw)
	if err != nil {
		return nil, err
	}
	if validated == nil {
		validated = []store.ContextDir{}
	}
	return &validated, nil
}

func storeContextDirsToAPI(in []store.ContextDir) *[]controlapi.ContextDir {
	if len(in) == 0 {
		return nil
	}
	out := make([]controlapi.ContextDir, 0, len(in))
	for _, d := range in {
		mode := controlapi.ContextDirMode(d.Mode)
		if mode == "" {
			mode = controlapi.Rw
		}
		out = append(out, controlapi.ContextDir{Path: d.Path, Mode: &mode})
	}
	return &out
}

func apiContextDirsToConfig(in *[]controlapi.ContextDir) ([]config.ContextDir, error) {
	converted, err := apiContextDirsToStore(in)
	if err != nil || converted == nil {
		return nil, err
	}
	out := make([]config.ContextDir, 0, len(*converted))
	for _, d := range *converted {
		out = append(out, config.ContextDir{Path: d.Path, Mode: d.Mode})
	}
	return out, nil
}

func configContextDirsToAPI(in []config.ContextDir) *[]controlapi.ContextDir {
	if len(in) == 0 {
		return nil
	}
	out := make([]controlapi.ContextDir, 0, len(in))
	for _, d := range in {
		m := d.Mode
		if m == "" {
			m = "rw"
		}
		mode := controlapi.ContextDirMode(m)
		out = append(out, controlapi.ContextDir{Path: d.Path, Mode: &mode})
	}
	return &out
}

func (s *Server) CreateSession(w http.ResponseWriter, r *http.Request) {
	var req controlapi.CreateSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if strings.TrimSpace(req.AgentName) == "" || strings.TrimSpace(req.WorkspaceRoot) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "agent_name and workspace_root are required")
		return
	}
	ctxDirsPtr, err := apiContextDirsToStore(req.ContextDirs)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_context_dir", err.Error())
		return
	}
	var ctxDirs []store.ContextDir
	if ctxDirsPtr != nil {
		ctxDirs = *ctxDirsPtr
	}

	title := ""
	if req.Title != nil {
		title = *req.Title
	}
	policyProfile := ""
	if req.PolicyProfile != nil {
		policyProfile = *req.PolicyProfile
	}

	rec, err := s.cfg.Store.CreateSession(r.Context(), store.CreateSessionParams{
		ParentID:      req.ParentId,
		Title:         title,
		AgentName:     req.AgentName,
		WorkspaceRoot: req.WorkspaceRoot,
		ContextDirs:   ctxDirs,
		PolicyProfile: policyProfile,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}

	s.cfg.Broker.Publish("session.created", "", rec.SessionID, "", map[string]any{
		"session_id":     rec.SessionID,
		"agent_name":     rec.AgentName,
		"workspace_root": rec.WorkspaceRoot,
		"context_dirs":   rec.ContextDirs,
		"policy_profile": rec.PolicyProfile,
		"title":          rec.Title,
	})

	writeJSON(w, http.StatusCreated, sessionToAPI(rec))
}

func (s *Server) ForkSession(w http.ResponseWriter, r *http.Request, sessionId string) {
	var req controlapi.ForkSessionRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	rec, err := s.cfg.Store.ForkSession(r.Context(), sessionId, derefStr(req.Title))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "session_not_found", fmt.Sprintf("session %q not found", sessionId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	s.cfg.Broker.Publish("session.forked", "", rec.SessionID, "", map[string]any{
		"session_id": rec.SessionID,
		"parent_id":  sessionId,
		"title":      rec.Title,
	})
	writeJSON(w, http.StatusCreated, sessionToAPI(rec))
}

func (s *Server) exportScanner() (*guard.Scanner, error) {
	if s.cfg.Gateway != nil {
		if sc := s.cfg.Gateway.Scanner(); sc != nil {
			return sc, nil
		}
	}
	return guard.NewScanner(guard.ModeRedact, nil)
}

func scrubText(sc *guard.Scanner, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	out, _, err := sc.ScrubBytes([]byte(raw))
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func scrubTextPtr(sc *guard.Scanner, p *string) (*string, error) {
	if p == nil {
		return nil, nil
	}
	cleaned, err := scrubText(sc, *p)
	if err != nil {
		return nil, err
	}
	return &cleaned, nil
}

func (s *Server) ExportSession(w http.ResponseWriter, r *http.Request, sessionId string) {
	ctx := r.Context()
	rec, err := s.cfg.Store.GetSession(ctx, sessionId)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "session_not_found", fmt.Sprintf("session %q not found", sessionId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}

	sc, err := s.exportScanner()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "redaction_error", fmt.Sprintf("init export scanner: %v", err))
		return
	}

	apiSession := s.enrichSessionAPI(ctx, rec)
	if apiSession.Title, err = scrubText(sc, apiSession.Title); err != nil {
		writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
		return
	}
	if apiSession.StateJson, err = scrubText(sc, apiSession.StateJson); err != nil {
		writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
		return
	}
	if apiSession.LastPrompt, err = scrubTextPtr(sc, apiSession.LastPrompt); err != nil {
		writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
		return
	}

	turnsOut := make([]controlapi.SessionTurn, 0)
	if s.cfg.Runtime != nil {
		turns, terr := s.cfg.Runtime.ListSessionTurns(ctx, sessionId)
		if terr != nil {
			writeError(w, http.StatusInternalServerError, "storage_error", terr.Error())
			return
		}
		turnsOut = make([]controlapi.SessionTurn, 0, len(turns))
		for _, t := range turns {
			cleanText, err := scrubText(sc, t.Text)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
				return
			}
			var thinkPtr, namePtr, argsPtr, statusPtr *string
			if t.Thinking != "" {
				v, err := scrubText(sc, t.Thinking)
				if err != nil {
					writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
					return
				}
				thinkPtr = &v
			}
			if t.ToolName != "" {
				v := t.ToolName
				namePtr = &v
			}
			if t.ToolArgs != "" {
				v, err := scrubText(sc, t.ToolArgs)
				if err != nil {
					writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
					return
				}
				argsPtr = &v
			}
			if t.ToolStatus != "" {
				v := t.ToolStatus
				statusPtr = &v
			}
			turnsOut = append(turnsOut, controlapi.SessionTurn{
				Id:          t.ID,
				Role:        controlapi.SessionTurnRole(t.Role),
				Text:        cleanText,
				Thinking:    thinkPtr,
				ToolName:    namePtr,
				ToolArgs:    argsPtr,
				ToolStatus:  statusPtr,
				CreatedAtNs: t.CreatedAtNS,
			})
		}
	}

	rawEvents, err := s.cfg.Store.ListADKEvents(ctx, sessionId)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	eventsOut := make([]controlapi.SessionExportEvent, 0, len(rawEvents))
	for _, ev := range rawEvents {
		cleanPayload, err := scrubText(sc, ev.PayloadJSON)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
			return
		}
		eventsOut = append(eventsOut, controlapi.SessionExportEvent{
			EventId:      ev.EventID,
			InvocationId: ev.InvocationID,
			Author:       ev.Author,
			Kind:         ev.Kind,
			PayloadJson:  cleanPayload,
			TokenCount:   ev.TokenCount,
			IsCheckpoint: ev.IsCheckpoint,
			CreatedAtNs:  ev.CreatedAtNS,
		})
	}

	rawArtifacts, err := s.cfg.Store.ListArtifacts(ctx, sessionId)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	artifactsOut := make([]controlapi.SessionExportArtifact, 0, len(rawArtifacts))
	for _, art := range rawArtifacts {
		cleanSummary, err := scrubText(sc, art.SummaryText)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
			return
		}
		artifactsOut = append(artifactsOut, controlapi.SessionExportArtifact{
			ArtifactId:  art.ArtifactID,
			Sha256:      art.SHA256,
			MimeType:    art.MimeType,
			ByteSize:    art.ByteSize,
			SummaryText: cleanSummary,
			CreatedAtNs: art.CreatedAtNS,
		})
	}

	rawApprovals, err := s.cfg.Store.ListApprovalsAudit(ctx, sessionId)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	approvalsOut := make([]controlapi.ApprovalAuditEntry, 0, len(rawApprovals))
	for _, ap := range rawApprovals {
		cleanArgs, err := scrubText(sc, ap.ArgsSummary)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
			return
		}
		var reasonPtr *string
		if ap.Reason != "" {
			v, err := scrubText(sc, ap.Reason)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "redaction_error", err.Error())
				return
			}
			reasonPtr = &v
		}
		var decidedPtr *int64
		if ap.DecidedAtNS > 0 {
			v := ap.DecidedAtNS
			decidedPtr = &v
		}
		approvalsOut = append(approvalsOut, controlapi.ApprovalAuditEntry{
			ApprovalId:     ap.ApprovalID,
			SessionId:      ap.SessionID,
			ToolName:       ap.ToolName,
			CapabilityTier: ap.CapabilityTier,
			ArgsSummary:    cleanArgs,
			Decision:       ap.Decision,
			DecidedBy:      ap.DecidedBy,
			Reason:         reasonPtr,
			CreatedAtNs:    ap.CreatedAtNS,
			DecidedAtNs:    decidedPtr,
		})
	}

	writeJSON(w, http.StatusOK, controlapi.SessionExportResponse{
		SchemaVersion: 1,
		ExportedAtNs:  time.Now().UnixNano(),
		Session:       apiSession,
		Turns:         turnsOut,
		Events:        eventsOut,
		Artifacts:     artifactsOut,
		Approvals:     approvalsOut,
	})
}

func (s *Server) DeleteSession(w http.ResponseWriter, r *http.Request, sessionId string) {
	var err error
	if s.cfg.Runtime != nil {
		err = s.cfg.Runtime.DeleteSession(r.Context(), sessionId)
	} else {
		err = s.cfg.Store.DeleteSession(r.Context(), sessionId)
		if err == nil {
			s.cfg.Broker.Publish("session.deleted", "", sessionId, "", map[string]any{
				"session_id": sessionId,
			})
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "session_not_found", fmt.Sprintf("session %q not found", sessionId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, controlapi.DeleteSessionResponse{
		SessionId: sessionId,
		Deleted:   true,
	})
}

func (s *Server) UpdateSession(w http.ResponseWriter, r *http.Request, sessionId string) {
	var req controlapi.UpdateSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	title := strings.TrimSpace(derefStr(req.Title))
	autoGen := req.AutoGenerate != nil && *req.AutoGenerate
	hasTitleChange := title != "" || autoGen
	hasWSChange := req.WorkspaceRoot != nil || req.ContextDirs != nil
	if !hasTitleChange && !hasWSChange {
		writeError(w, http.StatusBadRequest, "invalid_request", "title, auto_generate=true, workspace_root, or context_dirs is required")
		return
	}

	var normWS *string
	if req.WorkspaceRoot != nil {
		p, err := runtime.ValidateAndNormalizeDir(*req.WorkspaceRoot)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_workspace", err.Error())
			return
		}
		normWS = &p
	}
	normDirs, err := apiContextDirsToStore(req.ContextDirs)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_context_dir", err.Error())
		return
	}

	var updated store.SessionRecord
	if hasTitleChange {
		if s.cfg.Runtime != nil {
			updated, err = s.cfg.Runtime.RenameSession(r.Context(), sessionId, title, autoGen)
		} else {
			nextTitle := title
			if autoGen && nextTitle == "" {
				rec, gerr := s.cfg.Store.GetSession(r.Context(), sessionId)
				if gerr != nil {
					err = gerr
				} else {
					base := strings.TrimSpace(filepath.Base(rec.WorkspaceRoot))
					if base == "" || base == "." || base == string(filepath.Separator) {
						nextTitle = "Untitled session"
					} else {
						nextTitle = base + " session"
					}
				}
			}
			if err == nil {
				updated, err = s.cfg.Store.UpdateSessionTitle(r.Context(), sessionId, nextTitle)
			}
			if err == nil && !hasWSChange {
				s.cfg.Broker.Publish("session.updated", "", updated.SessionID, "", map[string]any{
					"session_id":     updated.SessionID,
					"title":          updated.Title,
					"workspace_root": updated.WorkspaceRoot,
					"context_dirs":   updated.ContextDirs,
				})
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "session_not_found", fmt.Sprintf("session %q not found", sessionId))
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
			return
		}
	}

	if hasWSChange {
		if s.cfg.Runtime != nil {
			updated, err = s.cfg.Runtime.UpdateSessionWorkspace(r.Context(), sessionId, normWS, normDirs)
		} else {
			updated, err = s.cfg.Store.UpdateSessionWorkspace(r.Context(), sessionId, normWS, normDirs)
			if err == nil {
				s.cfg.Broker.Publish("session.updated", "", updated.SessionID, "", map[string]any{
					"session_id":     updated.SessionID,
					"title":          updated.Title,
					"workspace_root": updated.WorkspaceRoot,
					"context_dirs":   updated.ContextDirs,
				})
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "session_not_found", fmt.Sprintf("session %q not found", sessionId))
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
			return
		}
	}

	writeJSON(w, http.StatusOK, s.enrichSessionAPI(r.Context(), updated))
}

func (s *Server) GetBudgets(w http.ResponseWriter, r *http.Request, params controlapi.GetBudgetsParams) {
	sid := derefStr(params.SessionId)
	if s.cfg.Gateway == nil {
		writeJSON(w, http.StatusOK, controlapi.BudgetSummary{
			OnExceed: "deny_cloud_allow_local",
		})
		return
	}
	st, err := s.cfg.Gateway.BudgetSnapshot(r.Context(), sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	var reasonPtr *string
	if st.Reason != "" {
		v := st.Reason
		reasonPtr = &v
	}
	writeJSON(w, http.StatusOK, controlapi.BudgetSummary{
		SessionUsd:             st.SessionUSD,
		SessionTokens:          st.SessionTokens,
		DailyUsd:               st.DailyUSD,
		MonthlyUsd:             st.MonthlyUSD,
		PerSessionUsdCap:       st.Caps.PerSessionUSD,
		DailyUsdCap:            st.Caps.DailyUSD,
		MonthlyUsdCap:          st.Caps.MonthlyUSD,
		PerSessionMaxTokensCap: st.Caps.PerSessionMaxTokens,
		OnExceed:               st.Caps.OnExceed,
		Exceeded:               st.Exceeded,
		Reason:                 reasonPtr,
	})
}

func (s *Server) ListApprovalAudit(w http.ResponseWriter, r *http.Request, params controlapi.ListApprovalAuditParams) {
	recs, err := s.cfg.Store.ListApprovalsAudit(r.Context(), derefStr(params.SessionId))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	entries := make([]controlapi.ApprovalAuditEntry, 0, len(recs))
	for _, rec := range recs {
		var reasonPtr *string
		if rec.Reason != "" {
			v := rec.Reason
			reasonPtr = &v
		}
		var decidedPtr *int64
		if rec.DecidedAtNS > 0 {
			v := rec.DecidedAtNS
			decidedPtr = &v
		}
		entries = append(entries, controlapi.ApprovalAuditEntry{
			ApprovalId:     rec.ApprovalID,
			SessionId:      rec.SessionID,
			ToolName:       rec.ToolName,
			CapabilityTier: rec.CapabilityTier,
			ArgsSummary:    rec.ArgsSummary,
			Decision:       rec.Decision,
			DecidedBy:      rec.DecidedBy,
			Reason:         reasonPtr,
			CreatedAtNs:    rec.CreatedAtNS,
			DecidedAtNs:    decidedPtr,
		})
	}
	writeJSON(w, http.StatusOK, controlapi.ApprovalAuditListResponse{Entries: entries})
}

func (s *Server) ListEvals(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Eval == nil {
		writeJSON(w, http.StatusOK, controlapi.EvalRunListResponse{Runs: []controlapi.EvalRunSummary{}})
		return
	}
	recs, err := s.cfg.Eval.ListRuns(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	runs := make([]controlapi.EvalRunSummary, 0, len(recs))
	for _, rec := range recs {
		var models []string
		var rows []eval.ModelSummary
		_ = json.Unmarshal([]byte(rec.ModelsJSON), &models)
		_ = json.Unmarshal([]byte(rec.SummaryJSON), &rows)
		if models == nil {
			models = []string{}
		}
		runs = append(runs, controlapi.EvalRunSummary{
			EvalRunId:   rec.EvalRunID,
			SuiteName:   rec.SuiteName,
			Mode:        rec.Mode,
			Models:      models,
			CreatedAtNs: rec.CreatedAtNS,
			SummaryRows: evalSummariesToAPI(rows),
		})
	}
	writeJSON(w, http.StatusOK, controlapi.EvalRunListResponse{Runs: runs})
}

func (s *Server) RunEval(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Eval == nil {
		writeError(w, http.StatusServiceUnavailable, "eval_unavailable", "Eval engine is not attached")
		return
	}
	var req controlapi.RunEvalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if strings.TrimSpace(req.SuiteName) == "" && strings.TrimSpace(derefStr(req.SuitePath)) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "suite_name or suite_path is required")
		return
	}
	mode := ""
	if req.Mode != nil {
		mode = string(*req.Mode)
	}
	var models []string
	if req.Models != nil {
		models = *req.Models
	}
	rep, err := s.cfg.Eval.RunSuite(r.Context(), eval.RunSuiteRequest{
		SuiteName: req.SuiteName,
		SuitePath: derefStr(req.SuitePath),
		Mode:      mode,
		Models:    models,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "eval_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, evalReportToAPI(rep))
}

func (s *Server) GetEval(w http.ResponseWriter, r *http.Request, evalRunId string) {
	if s.cfg.Eval == nil {
		writeError(w, http.StatusServiceUnavailable, "eval_unavailable", "Eval engine is not attached")
		return
	}
	rep, err := s.cfg.Eval.GetRun(r.Context(), evalRunId)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "eval_not_found", fmt.Sprintf("eval run %q not found", evalRunId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, evalReportToAPI(rep))
}

func evalSummariesToAPI(rows []eval.ModelSummary) []controlapi.EvalModelSummary {
	out := make([]controlapi.EvalModelSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, controlapi.EvalModelSummary{
			Model:          r.Model,
			Mode:           r.Mode,
			Passed:         r.Passed,
			Total:          r.Total,
			ToolAccuracy:   r.ToolAccuracy,
			SchemaValidity: r.SchemaValidity,
			P50TtftMs:      r.P50TTFTMS,
			AvgTokPerSec:   r.AvgTokPerSec,
			TotalCostUsd:   r.TotalCostUSD,
		})
	}
	return out
}

func evalReportToAPI(rep *eval.RunReport) controlapi.EvalRunDetail {
	models := rep.Models
	if models == nil {
		models = []string{}
	}
	results := make([]controlapi.EvalCaseResult, 0, len(rep.Results))
	for _, cr := range rep.Results {
		scores := make([]controlapi.EvalGraderOutcome, 0, len(cr.Scores))
		for _, sc := range cr.Scores {
			var reasonPtr *string
			if sc.Reason != "" {
				v := sc.Reason
				reasonPtr = &v
			}
			scores = append(scores, controlapi.EvalGraderOutcome{
				Type:   sc.Type,
				Passed: sc.Passed,
				Score:  sc.Score,
				Reason: reasonPtr,
			})
		}
		var diffPtr *string
		if cr.Diff != "" {
			v := cr.Diff
			diffPtr = &v
		}
		results = append(results, controlapi.EvalCaseResult{
			CassetteSha256: cr.CassetteSHA256,
			CassetteName:   cr.CassetteName,
			Model:          cr.Model,
			Passed:         cr.Passed,
			Scores:         scores,
			Diff:           diffPtr,
		})
	}
	return controlapi.EvalRunDetail{
		EvalRunId:   rep.EvalRunID,
		SuiteName:   rep.SuiteName,
		Mode:        rep.Mode,
		Models:      models,
		CreatedAtNs: rep.CreatedAtNS,
		SummaryRows: evalSummariesToAPI(rep.SummaryRows),
		Results:     results,
	}
}

func (s *Server) ListLanes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, controlapi.LaneListResponse{Lanes: s.currentLanes()})
}

func (s *Server) ListApprovals(w http.ResponseWriter, _ *http.Request) {
	if s.cfg.Runtime == nil {
		writeJSON(w, http.StatusOK, controlapi.ApprovalListResponse{Approvals: []controlapi.ApprovalRequest{}})
		return
	}
	pending := s.cfg.Runtime.ListPendingApprovals()
	out := make([]controlapi.ApprovalRequest, 0, len(pending))
	for _, p := range pending {
		out = append(out, approvalToAPI(p))
	}
	writeJSON(w, http.StatusOK, controlapi.ApprovalListResponse{Approvals: out})
}

func (s *Server) DecideApproval(w http.ResponseWriter, r *http.Request, approvalId string) {
	var req controlapi.ApprovalDecisionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if !req.Decision.Valid() {
		writeError(w, http.StatusBadRequest, "invalid_decision", "decision must be approve_once, approve_session, or deny")
		return
	}
	if s.cfg.Runtime == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime_unavailable", "Plane 2 runtime is not attached")
		return
	}
	reason := derefStr(req.Reason)
	res, err := s.cfg.Runtime.DecideApproval(r.Context(), approvalId, string(req.Decision), reason, "tui")
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "approval_not_found", fmt.Sprintf("approval %q not found", approvalId))
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_decision", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, controlapi.ApprovalDecisionResponse{
		ApprovalId:  res.ApprovalID,
		Status:      controlapi.ApprovalDecisionResponseStatus(res.Decision),
		DecidedAtNs: res.DecidedAtNS,
	})
}

func (s *Server) StartRun(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Runtime == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime_unavailable", "Plane 2 runtime is not attached")
		return
	}
	var req controlapi.StartRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "prompt is required")
		return
	}
	var genOpts runtime.GenerationOptions
	var autoCompact *bool
	var compactThreshold *float64
	if req.Generation != nil {
		g := req.Generation
		if g.Temperature != nil {
			if *g.Temperature < 0 || *g.Temperature > 2 {
				writeError(w, http.StatusBadRequest, "invalid_request", "temperature must be between 0 and 2")
				return
			}
			v := *g.Temperature
			genOpts.Temperature = &v
		}
		if g.TopP != nil {
			if *g.TopP <= 0 || *g.TopP > 1 {
				writeError(w, http.StatusBadRequest, "invalid_request", "top_p must be in (0, 1]")
				return
			}
			v := *g.TopP
			genOpts.TopP = &v
		}
		if g.TopK != nil {
			if *g.TopK < 0 {
				writeError(w, http.StatusBadRequest, "invalid_request", "top_k must be >= 0")
				return
			}
			v := int(*g.TopK)
			genOpts.TopK = &v
		}
		if g.MinP != nil {
			if *g.MinP < 0 || *g.MinP > 1 {
				writeError(w, http.StatusBadRequest, "invalid_request", "min_p must be between 0 and 1")
				return
			}
			v := *g.MinP
			genOpts.MinP = &v
		}
		if g.RepeatPenalty != nil {
			if *g.RepeatPenalty <= 0 {
				writeError(w, http.StatusBadRequest, "invalid_request", "repeat_penalty must be > 0")
				return
			}
			v := *g.RepeatPenalty
			genOpts.RepeatPenalty = &v
		}
		if g.PresencePenalty != nil {
			v := *g.PresencePenalty
			genOpts.PresencePenalty = &v
		}
		if g.FrequencyPenalty != nil {
			v := *g.FrequencyPenalty
			genOpts.FrequencyPenalty = &v
		}
		if g.MaxTokens != nil {
			if *g.MaxTokens <= 0 {
				writeError(w, http.StatusBadRequest, "invalid_request", "max_tokens must be > 0")
				return
			}
			v := int(*g.MaxTokens)
			genOpts.MaxTokens = &v
		}
		if g.Seed != nil {
			v := int(*g.Seed)
			genOpts.Seed = &v
		}
		if g.AutoCompact != nil {
			v := *g.AutoCompact
			autoCompact = &v
		}
		if g.CompactThreshold != nil {
			if *g.CompactThreshold < 0.30 || *g.CompactThreshold > 0.95 {
				writeError(w, http.StatusBadRequest, "invalid_request", "compact_threshold must be between 0.30 and 0.95")
				return
			}
			v := *g.CompactThreshold
			compactThreshold = &v
		}
	}
	ctxDirsPtr, err := apiContextDirsToStore(req.ContextDirs)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_context_dir", err.Error())
		return
	}
	var ctxDirs []store.ContextDir
	if ctxDirsPtr != nil {
		ctxDirs = *ctxDirsPtr
	}
	rec, err := s.cfg.Runtime.StartRun(r.Context(), runtime.StartRunParams{
		SessionID:        derefStr(req.SessionId),
		AgentName:        derefStr(req.AgentName),
		Title:            derefStr(req.Title),
		Prompt:           req.Prompt,
		WorkspaceRoot:    derefStr(req.WorkspaceRoot),
		ContextDirs:      ctxDirs,
		Model:            derefStr(req.Model),
		PolicyProfile:    derefStr(req.PolicyProfile),
		Generation:       genOpts,
		AutoCompact:      autoCompact,
		CompactThreshold: compactThreshold,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "runtime_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, runSummaryToAPI(rec))
}

func (s *Server) runActionOrError(w http.ResponseWriter, runId string, fn func(string) (runtime.RunRecord, error)) (runtime.RunRecord, bool) {
	if s.cfg.Runtime == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime_unavailable", "Plane 2 runtime is not attached")
		return runtime.RunRecord{}, false
	}
	rec, err := fn(runId)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run_not_found", fmt.Sprintf("run %q not found", runId))
		return runtime.RunRecord{}, false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "runtime_error", err.Error())
		return runtime.RunRecord{}, false
	}
	return rec, true
}

func (s *Server) GetRun(w http.ResponseWriter, _ *http.Request, runId string) {
	rec, ok := s.runActionOrError(w, runId, s.cfg.Runtime.GetRun)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, runDetailToAPI(rec))
}

func (s *Server) CancelRun(w http.ResponseWriter, _ *http.Request, runId string) {
	rec, ok := s.runActionOrError(w, runId, s.cfg.Runtime.CancelRun)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, runSummaryToAPI(rec))
}

func (s *Server) SteerRun(w http.ResponseWriter, r *http.Request, runId string) {
	if s.cfg.Runtime == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime_unavailable", "Plane 2 runtime is not attached")
		return
	}
	var req controlapi.SteerRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	mode := "inject"
	if req.Mode != nil {
		mode = string(*req.Mode)
	}
	sr, pendingCount, err := s.cfg.Runtime.SteerRun(r.Context(), runId, req.Message, mode)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run_not_found", fmt.Sprintf("run %q not found", runId))
		return
	}
	if errors.Is(err, runtime.ErrRunNotActive) {
		writeError(w, http.StatusConflict, "run_not_active", err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_steer", err.Error())
		return
	}
	rec, _ := s.cfg.Runtime.GetRun(runId)
	writeJSON(w, http.StatusOK, controlapi.SteerRunResponse{
		SteerId:      sr.SteerID,
		RunId:        runId,
		SessionId:    rec.SessionID,
		Mode:         controlapi.SteerRunResponseMode(sr.Mode),
		Applied:      sr.Applied,
		PendingCount: int64(pendingCount),
		CreatedAtNs:  sr.CreatedAtNS,
	})
}

func (s *Server) GetSessionQueue(w http.ResponseWriter, _ *http.Request, sessionId string) {
	if s.cfg.Runtime == nil {
		writeJSON(w, http.StatusOK, controlapi.SessionQueueResponse{
			SessionId: sessionId,
			Queued:    []controlapi.RunSummary{},
		})
		return
	}
	activeID, queued := s.cfg.Runtime.GetSessionQueue(sessionId)
	var activePtr *string
	if activeID != "" {
		v := activeID
		activePtr = &v
	}
	out := make([]controlapi.RunSummary, 0, len(queued))
	for _, rec := range queued {
		out = append(out, runSummaryToAPI(rec))
	}
	writeJSON(w, http.StatusOK, controlapi.SessionQueueResponse{
		SessionId:   sessionId,
		ActiveRunId: activePtr,
		Queued:      out,
	})
}

func (s *Server) ClearSessionQueue(w http.ResponseWriter, _ *http.Request, sessionId string) {
	if s.cfg.Runtime == nil {
		writeJSON(w, http.StatusOK, controlapi.ClearQueueResponse{
			SessionId:    sessionId,
			ClearedCount: 0,
		})
		return
	}
	cleared := s.cfg.Runtime.ClearSessionQueue(sessionId)
	writeJSON(w, http.StatusOK, controlapi.ClearQueueResponse{
		SessionId:    sessionId,
		ClearedCount: int64(cleared),
	})
}

func (s *Server) CompactSession(w http.ResponseWriter, r *http.Request, sessionId string) {
	if s.cfg.Runtime == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime_unavailable", "Plane 2 runtime is not attached")
		return
	}
	var req controlapi.CompactSessionRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
	}
	retainEvents := 2
	if req.RetainEvents != nil {
		if *req.RetainEvents < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "retain_events must be >= 0")
			return
		}
		retainEvents = int(*req.RetainEvents)
	}
	res, err := s.cfg.Runtime.CompactSession(r.Context(), sessionId, derefStr(req.Model), derefStr(req.Instructions), retainEvents)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "session_not_found", fmt.Sprintf("session %q not found", sessionId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "compact_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, controlapi.CompactSessionResponse{
		SessionId:        res.SessionID,
		EventsSummarized: int64(res.EventsSummarized),
		TokensBefore:     res.TokensBefore,
		TokensAfter:      res.TokensAfter,
		ContextWindow:    int64(res.ContextWindow),
		Summary:          res.Summary,
	})
}

func (s *Server) GetSessionSnapshot(w http.ResponseWriter, r *http.Request, sessionId string) {
	rec, err := s.cfg.Store.GetSession(r.Context(), sessionId)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "session_not_found", fmt.Sprintf("session %q not found", sessionId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}

	resp := controlapi.SessionSnapshotResponse{
		Session:          s.enrichSessionAPI(r.Context(), rec),
		Queued:           []controlapi.RunSummary{},
		PendingApprovals: []controlapi.ApprovalRequest{},
		Turns:            []controlapi.SessionTurn{},
	}
	if s.cfg.Runtime != nil {
		live := s.cfg.Runtime.SessionLiveSnapshot(sessionId)
		if live.ActiveRun != nil {
			rd := runDetailToAPI(*live.ActiveRun)
			resp.ActiveRun = &rd
		}
		for _, qr := range live.Queued {
			resp.Queued = append(resp.Queued, runSummaryToAPI(qr))
		}
		for _, p := range live.PendingApprovals {
			resp.PendingApprovals = append(resp.PendingApprovals, approvalToAPI(p))
		}
		turns, terr := s.cfg.Runtime.ListSessionTurns(r.Context(), sessionId)
		if terr != nil {
			writeError(w, http.StatusInternalServerError, "storage_error", terr.Error())
			return
		}
		for _, t := range turns {
			var thinkPtr, namePtr, argsPtr, statusPtr *string
			if t.Thinking != "" {
				v := t.Thinking
				thinkPtr = &v
			}
			if t.ToolName != "" {
				v := t.ToolName
				namePtr = &v
			}
			if t.ToolArgs != "" {
				v := t.ToolArgs
				argsPtr = &v
			}
			if t.ToolStatus != "" {
				v := t.ToolStatus
				statusPtr = &v
			}
			resp.Turns = append(resp.Turns, controlapi.SessionTurn{
				Id:          t.ID,
				Role:        controlapi.SessionTurnRole(t.Role),
				Text:        t.Text,
				Thinking:    thinkPtr,
				ToolName:    namePtr,
				ToolArgs:    argsPtr,
				ToolStatus:  statusPtr,
				CreatedAtNs: t.CreatedAtNS,
			})
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) ListTraces(w http.ResponseWriter, r *http.Request, params controlapi.ListTracesParams) {
	filter := store.TraceFilter{}
	if params.Limit != nil {
		filter.Limit = int(*params.Limit)
	}
	if params.CallerTag != nil {
		filter.CallerTag = *params.CallerTag
	}
	if params.Lane != nil {
		filter.Lane = *params.Lane
	}
	if params.RepairedOnly != nil {
		filter.RepairedOnly = *params.RepairedOnly
	}
	recs, err := s.cfg.Store.ListProxyTraces(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	out := make([]controlapi.ProxyTrace, 0, len(recs))
	for _, rec := range recs {
		out = append(out, traceToAPI(rec))
	}
	writeJSON(w, http.StatusOK, controlapi.ProxyTraceListResponse{Traces: out})
}

func (s *Server) GetTrace(w http.ResponseWriter, r *http.Request, traceId string) {
	if s.cfg.Gateway != nil {
		detail, err := s.cfg.Gateway.GetTraceDetail(r.Context(), traceId)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "trace_not_found", fmt.Sprintf("trace %q not found", traceId))
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, controlapi.ProxyTraceDetail{
			Trace:               traceToAPI(detail.Trace),
			RawToolPreview:      detail.RawToolPreview,
			RepairedToolPreview: detail.RepairedToolPreview,
			RequestPreview:      detail.RequestPreview,
			ResponsePreview:     detail.ResponsePreview,
		})
		return
	}
	rec, err := s.cfg.Store.GetProxyTrace(r.Context(), traceId)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "trace_not_found", fmt.Sprintf("trace %q not found", traceId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, controlapi.ProxyTraceDetail{Trace: traceToAPI(rec)})
}

func (s *Server) ListCassettes(w http.ResponseWriter, _ *http.Request) {
	if s.cfg.Gateway == nil {
		writeJSON(w, http.StatusOK, controlapi.CassetteListResponse{Cassettes: []controlapi.CassetteSummary{}})
		return
	}
	list, err := s.cfg.Gateway.ListCassettes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cassette_error", err.Error())
		return
	}
	out := make([]controlapi.CassetteSummary, 0, len(list))
	for _, c := range list {
		out = append(out, controlapi.CassetteSummary{
			CassetteSha256: c.CassetteSHA256,
			IngressDialect: c.IngressDialect,
			EgressDialect:  c.EgressDialect,
			Lane:           c.Lane,
			ModelServed:    c.ModelServed,
			PrefixHash:     c.PrefixHash,
			RedactionCount: c.RedactionCount,
			ChunkCount:     c.ChunkCount,
			RecordedAt:     c.RecordedAt,
		})
	}
	writeJSON(w, http.StatusOK, controlapi.CassetteListResponse{Cassettes: out})
}

func (s *Server) SaveCassette(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Gateway == nil {
		writeError(w, http.StatusNotFound, "gateway_unavailable", "Plane 1 gateway is not attached")
		return
	}
	var req controlapi.SaveCassetteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	sum, err := s.cfg.Gateway.SaveCassetteFromTrace(r.Context(), req.TraceId)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "trace_not_found", fmt.Sprintf("trace %q not found or buffer expired", req.TraceId))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cassette_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, controlapi.CassetteSummary{
		CassetteSha256: sum.CassetteSHA256,
		IngressDialect: sum.IngressDialect,
		EgressDialect:  sum.EgressDialect,
		Lane:           sum.Lane,
		ModelServed:    sum.ModelServed,
		PrefixHash:     sum.PrefixHash,
		RedactionCount: sum.RedactionCount,
		ChunkCount:     sum.ChunkCount,
		RecordedAt:     sum.RecordedAt,
	})
}

func (s *Server) ReplayCassette(w http.ResponseWriter, r *http.Request, cassetteSha256 string) {
	if s.cfg.Gateway == nil {
		writeError(w, http.StatusNotFound, "gateway_unavailable", "Plane 1 gateway is not attached")
		return
	}
	var req controlapi.ReplayCassetteRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	targetModel := ""
	if req.TargetModel != nil {
		targetModel = *req.TargetModel
	}
	mode := "replay"
	if req.Mode != nil {
		mode = string(*req.Mode)
	}
	out, err := s.cfg.Gateway.ReplayCassette(r.Context(), cassetteSha256, targetModel, mode)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "cassette_not_found", fmt.Sprintf("cassette %q not found", cassetteSha256))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "replay_error", err.Error())
		return
	}
	repairs := out.Repairs
	if repairs == nil {
		repairs = []string{}
	}
	writeJSON(w, http.StatusOK, controlapi.ReplayResult{
		CassetteSha256: out.CassetteSHA256,
		Mode:           controlapi.ReplayResultMode(out.Mode),
		ModelServed:    out.ModelServed,
		Repairs:        repairs,
		Thinking:       out.Thinking,
		ToolCallsJson:  out.ToolCallsJSON,
		TextPreview:    out.TextPreview,
		DurationMs:     out.DurationMS,
	})
}

func parseEventParams(r *http.Request) (uint64, map[string]bool, error) {
	var afterSeq uint64
	if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, nil, err
		}
		afterSeq = v
	}

	var topics map[string]bool
	if raw := strings.TrimSpace(r.URL.Query().Get("topics")); raw != "" {
		topics = make(map[string]bool)
		for _, t := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(t); trimmed != "" {
				topics[trimmed] = true
			}
		}
	}
	return afterSeq, topics, nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	afterSeq, topics, err := parseEventParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_after_seq", err.Error())
		return
	}
	if isWebSocketUpgrade(r) {
		s.handleEventsWS(w, r, afterSeq, topics)
		return
	}
	s.handleEventsSSE(w, r, afterSeq, topics)
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request, afterSeq uint64, topics map[string]bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "response writer does not support flushing")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch := s.cfg.Broker.Subscribe(r.Context(), afterSeq, topics)
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Seq, data); err != nil {
				if errors.Is(err, http.ErrAbortHandler) {
					return
				}
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) currentLanes() []controlapi.LaneSummary {
	if s.cfg.Gateway == nil {
		return defaultLanes()
	}
	snap := s.cfg.Gateway.LanesSnapshot()
	out := make([]controlapi.LaneSummary, 0, len(snap))
	for _, ls := range snap {
		var am *string
		if ls.ActiveModel != "" {
			v := ls.ActiveModel
			am = &v
		}
		out = append(out, controlapi.LaneSummary{
			Name:           ls.Name,
			Driver:         ls.Driver,
			State:          controlapi.LaneSummaryState(ls.State),
			ActiveModel:    am,
			ActiveRequests: ls.ActiveRequests,
			QueuedRequests: ls.QueuedRequests,
		})
	}
	return out
}

func defaultLanes() []controlapi.LaneSummary {
	return []controlapi.LaneSummary{
		{Name: "local-gpu", Driver: "llamacpp", State: controlapi.Unconfigured},
		{Name: "lan-gpu", Driver: "llamacpp", State: controlapi.Unconfigured},
		{Name: "cloud-fast", Driver: "gemini", State: controlapi.Unconfigured},
		{Name: "cloud-frontier", Driver: "anthropic", State: controlapi.Unconfigured},
	}
}

func traceToAPI(rec store.ProxyTraceRecord) controlapi.ProxyTrace {
	var repairs []string
	_ = json.Unmarshal([]byte(rec.RepairsJSON), &repairs)
	if repairs == nil {
		repairs = []string{}
	}
	var sesPtr *string
	if rec.SessionID != "" {
		v := rec.SessionID
		sesPtr = &v
	}
	var cassPtr *string
	if rec.CassetteSHA256 != "" {
		v := rec.CassetteSHA256
		cassPtr = &v
	}
	mode := controlapi.ProxyTraceMode(rec.Mode)
	if !mode.Valid() {
		mode = controlapi.ProxyTraceModeProxy
	}
	kv := controlapi.ProxyTraceKvPrefixStatus(rec.KVPrefixStatus)
	if !kv.Valid() {
		kv = controlapi.ProxyTraceKvPrefixStatusUnknown
	}
	return controlapi.ProxyTrace{
		TraceId:        rec.TraceID,
		SessionId:      sesPtr,
		CallerTag:      rec.CallerTag,
		Mode:           mode,
		IngressDialect: rec.IngressDialect,
		EgressDialect:  rec.EgressDialect,
		Lane:           rec.Lane,
		ModelRequested: rec.ModelRequested,
		ModelServed:    rec.ModelServed,
		PrefixHash:     rec.PrefixHash,
		KvPrefixStatus: kv,
		StatusCode:     rec.StatusCode,
		InputTokens:    rec.InputTokens,
		OutputTokens:   rec.OutputTokens,
		CachedTokens:   rec.CachedTokens,
		TtftMs:         rec.TTFTMS,
		TokensPerSec:   rec.TokensPerSec,
		CostUsd:        rec.CostUSD,
		Repairs:        repairs,
		RedactionCount: rec.RedactionCount,
		FallbackHops:   rec.FallbackHops,
		CassetteSha256: cassPtr,
		CreatedAtNs:    rec.CreatedAtNS,
	}
}

func (s *Server) enrichSessionAPI(ctx context.Context, rec store.SessionRecord) controlapi.Session {
	out := sessionToAPI(rec)
	idle := controlapi.SessionStatus("idle")
	if s.cfg.Runtime == nil {
		out.Status = &idle
		return out
	}
	live := s.cfg.Runtime.SessionLiveSnapshot(rec.SessionID)
	st := controlapi.SessionStatus(live.Status)
	out.Status = &st
	if live.ActiveRun != nil {
		rid := live.ActiveRun.RunID
		out.ActiveRunId = &rid
	}
	if live.ActiveModel != "" {
		m := live.ActiveModel
		out.ActiveModel = &m
	}
	if n := int64(len(live.Queued)); n > 0 {
		out.QueuedCount = &n
	}
	if n := int64(len(live.PendingApprovals)); n > 0 {
		out.PendingApprovals = &n
	}
	if live.ActiveStartedAtNS > 0 {
		ts := live.ActiveStartedAtNS
		out.ActiveStartedAtNs = &ts
	}
	if live.LastPrompt != "" {
		lp := live.LastPrompt
		out.LastPrompt = &lp
	}
	ctxTokens, ctxWindow := s.cfg.Runtime.SessionContextStats(ctx, rec.SessionID, live.ActiveModel)
	ctxWindow64 := int64(ctxWindow)
	out.ContextTokens = &ctxTokens
	out.ContextWindow = &ctxWindow64
	return out
}

func approvalToAPI(p policy.PendingApproval) controlapi.ApprovalRequest {
	var diffPtr *string
	if p.DiffPreview != "" {
		v := p.DiffPreview
		diffPtr = &v
	}
	var expPtr *int64
	if p.ExpiresAtNS > 0 {
		v := p.ExpiresAtNS
		expPtr = &v
	}
	return controlapi.ApprovalRequest{
		ApprovalId:     p.ApprovalID,
		SessionId:      p.SessionID,
		ToolName:       p.ToolName,
		CapabilityTier: controlapi.ApprovalRequestCapabilityTier(p.CapabilityTier),
		ArgsSummary:    p.ArgsSummary,
		DiffPreview:    diffPtr,
		SandboxProfile: p.SandboxProfile,
		Status:         controlapi.ApprovalRequestStatus(p.Status),
		CreatedAtNs:    p.CreatedAtNS,
		ExpiresAtNs:    expPtr,
	}
}

func sessionToAPI(rec store.SessionRecord) controlapi.Session {
	return controlapi.Session{
		SessionId:     rec.SessionID,
		ParentId:      rec.ParentID,
		Title:         rec.Title,
		AgentName:     rec.AgentName,
		WorkspaceRoot: rec.WorkspaceRoot,
		ContextDirs:   storeContextDirsToAPI(rec.ContextDirs),
		PolicyProfile: rec.PolicyProfile,
		StateJson:     rec.StateJSON,
		CreatedAtNs:   rec.CreatedAtNS,
		UpdatedAtNs:   rec.UpdatedAtNS,
	}
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func runSummaryToAPI(rec runtime.RunRecord) controlapi.RunSummary {
	var finished *int64
	if rec.FinishedAtNS > 0 {
		v := rec.FinishedAtNS
		finished = &v
	}
	var qpos *int64
	if rec.QueuePosition > 0 {
		v := rec.QueuePosition
		qpos = &v
	}
	var prof *string
	if rec.PolicyProfile != "" {
		v := rec.PolicyProfile
		prof = &v
	}
	return controlapi.RunSummary{
		RunId:         rec.RunID,
		SessionId:     rec.SessionID,
		Status:        controlapi.RunSummaryStatus(rec.Status),
		QueuePosition: qpos,
		PolicyProfile: prof,
		Model:         rec.Model,
		CreatedAtNs:   rec.CreatedAtNS,
		FinishedAtNs:  finished,
	}
}

func runDetailToAPI(rec runtime.RunRecord) controlapi.RunDetail {
	var finished *int64
	if rec.FinishedAtNS > 0 {
		v := rec.FinishedAtNS
		finished = &v
	}
	var errPtr *string
	if rec.Error != "" {
		v := rec.Error
		errPtr = &v
	}
	var qpos *int64
	if rec.QueuePosition > 0 {
		v := rec.QueuePosition
		qpos = &v
	}
	var prof *string
	if rec.PolicyProfile != "" {
		v := rec.PolicyProfile
		prof = &v
	}
	var stepsPtr *[]controlapi.StepItem
	if len(rec.Steps) > 0 {
		steps := make([]controlapi.StepItem, 0, len(rec.Steps))
		for _, st := range rec.Steps {
			steps = append(steps, controlapi.StepItem{
				Title:  st.Title,
				Status: controlapi.StepItemStatus(st.Status),
			})
		}
		stepsPtr = &steps
	}
	var steersPtr *[]controlapi.SteerRecord
	if len(rec.Steers) > 0 {
		steers := make([]controlapi.SteerRecord, 0, len(rec.Steers))
		for _, sr := range rec.Steers {
			steers = append(steers, controlapi.SteerRecord{
				SteerId:     sr.SteerID,
				Message:     sr.Message,
				Mode:        controlapi.SteerRecordMode(sr.Mode),
				Applied:     sr.Applied,
				CreatedAtNs: sr.CreatedAtNS,
			})
		}
		steersPtr = &steers
	}
	return controlapi.RunDetail{
		RunId:         rec.RunID,
		SessionId:     rec.SessionID,
		Status:        controlapi.RunDetailStatus(rec.Status),
		QueuePosition: qpos,
		PolicyProfile: prof,
		Model:         rec.Model,
		Prompt:        rec.Prompt,
		ResponseText:  rec.ResponseText,
		ThinkingText:  rec.ThinkingText,
		Error:         errPtr,
		Steps:         stepsPtr,
		Steers:        steersPtr,
		CreatedAtNs:   rec.CreatedAtNS,
		FinishedAtNs:  finished,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, controlapi.ErrorResponse{
		Error:   code,
		Message: msg,
	})
}

func isSecretKey(key string) bool {
	up := strings.ToUpper(key)
	for _, needle := range []string{"TOKEN", "SECRET", "KEY", "AUTH", "PASSWORD"} {
		if strings.Contains(up, needle) {
			return true
		}
	}
	return false
}

func maskSecretMap(in map[string]string) *map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		if isSecretKey(k) && v != "" {
			out[k] = "***"
		} else {
			out[k] = v
		}
	}
	return &out
}

func mergeSecretMap(in *map[string]string, existing map[string]string) map[string]string {
	if in == nil || len(*in) == 0 {
		return nil
	}
	out := make(map[string]string, len(*in))
	for k, v := range *in {
		if v == "***" && isSecretKey(k) && existing != nil && existing[k] != "" {
			out[k] = existing[k]
		} else {
			out[k] = v
		}
	}
	return out
}

func mcpServerToAPI(m config.MCPServerConfig) controlapi.MCPServerSpec {
	enabled := m.IsEnabled()
	spec := controlapi.MCPServerSpec{
		Name:    m.Name,
		Enabled: &enabled,
		Env:     maskSecretMap(m.Env),
		Headers: maskSecretMap(m.Headers),
	}
	if m.Transport != "" {
		t := controlapi.MCPServerSpecTransport(m.Transport)
		spec.Transport = &t
	}
	if m.Command != "" {
		v := m.Command
		spec.Command = &v
	}
	if len(m.Args) > 0 {
		args := append([]string{}, m.Args...)
		spec.Args = &args
	}
	if m.URL != "" {
		v := m.URL
		spec.Url = &v
	}
	if m.ToolPolicy != "" {
		p := controlapi.MCPServerSpecToolPolicy(m.ToolPolicy)
		spec.ToolPolicy = &p
	}
	return spec
}

func apiToMCPServer(spec controlapi.MCPServerSpec, existing *config.MCPServerConfig) config.MCPServerConfig {
	var prevEnv, prevHeaders map[string]string
	var prevTierDefaults map[string]string
	if existing != nil {
		prevEnv = existing.Env
		prevHeaders = existing.Headers
		prevTierDefaults = existing.TierDefaults
	}
	var args []string
	if spec.Args != nil {
		args = append([]string{}, *spec.Args...)
	}
	transport := ""
	if spec.Transport != nil {
		transport = string(*spec.Transport)
	}
	toolPolicy := ""
	if spec.ToolPolicy != nil {
		toolPolicy = string(*spec.ToolPolicy)
	}
	return config.MCPServerConfig{
		Name:         strings.TrimSpace(spec.Name),
		Enabled:      spec.Enabled,
		Transport:    transport,
		Command:      strings.TrimSpace(derefStr(spec.Command)),
		Args:         args,
		Env:          mergeSecretMap(spec.Env, prevEnv),
		URL:          strings.TrimSpace(derefStr(spec.Url)),
		Headers:      mergeSecretMap(spec.Headers, prevHeaders),
		ToolPolicy:   toolPolicy,
		TierDefaults: prevTierDefaults,
	}
}

func probeToAPI(p tools.MCPProbeResult) controlapi.MCPProbeResult {
	var errPtr, namePtr, verPtr *string
	if p.Error != "" {
		v := p.Error
		errPtr = &v
	}
	if p.ServerName != "" {
		v := p.ServerName
		namePtr = &v
	}
	if p.ServerVersion != "" {
		v := p.ServerVersion
		verPtr = &v
	}
	var toolsPtr *[]string
	if len(p.Tools) > 0 {
		list := append([]string{}, p.Tools...)
		toolsPtr = &list
	}
	return controlapi.MCPProbeResult{
		Name:          p.Name,
		Connected:     p.Connected,
		Transport:     p.Transport,
		ServerName:    namePtr,
		ServerVersion: verPtr,
		ToolCount:     int64(p.ToolCount),
		Tools:         toolsPtr,
		LatencyMs:     p.LatencyMS,
		Error:         errPtr,
	}
}

func (s *Server) configResponseLocked() controlapi.ConfigResponse {
	cfg := s.liveCfg
	servers := make([]controlapi.MCPServerSpec, 0, len(cfg.MCPServers))
	for _, m := range cfg.MCPServers {
		servers = append(servers, mcpServerToAPI(m))
	}
	onExceed := cfg.Budgets.OnExceed
	if onExceed == "" {
		onExceed = "deny_cloud_allow_local"
	}
	var sandboxDriver *controlapi.SandboxSettingsDriver
	if d := strings.TrimSpace(cfg.Sandbox.Driver); d != "" {
		v := controlapi.SandboxSettingsDriver(d)
		sandboxDriver = &v
	}
	var dockerImage *string
	if img := strings.TrimSpace(cfg.Sandbox.DockerImage); img != "" {
		v := img
		dockerImage = &v
	}
	var wsProvider *controlapi.WebSearchSettingsProvider
	if p := strings.ToLower(strings.TrimSpace(cfg.WebSearch.Provider)); p != "" {
		v := controlapi.WebSearchSettingsProvider(p)
		wsProvider = &v
	}
	var wsBaseURL *string
	if bu := strings.TrimSpace(cfg.WebSearch.BaseURL); bu != "" {
		v := bu
		wsBaseURL = &v
	}
	var wsAPIKeyEnv *string
	if ae := strings.TrimSpace(cfg.WebSearch.APIKeyEnv); ae != "" {
		v := ae
		wsAPIKeyEnv = &v
	}
	wsMaxResults := int64(cfg.WebSearch.MaxResults)
	if wsMaxResults == 0 {
		wsMaxResults = 8
	}
	wsTimeoutMS := cfg.WebSearch.Timeout.Milliseconds()
	if wsTimeoutMS == 0 {
		wsTimeoutMS = 10000
	}
	wsFetchMaxBytes := int64(cfg.WebSearch.FetchMaxBytes)
	if wsFetchMaxBytes == 0 {
		wsFetchMaxBytes = 128 * 1024
	}
	return controlapi.ConfigResponse{
		ConfigPath:  s.cfg.ConfigPath,
		Writable:    strings.TrimSpace(s.cfg.ConfigPath) != "",
		ProxyListen: s.cfg.ProxyListen,
		Guardrails: controlapi.GuardrailsSettings{
			SecretMode:           controlapi.GuardrailsSettingsSecretMode(cfg.Guardrails.SecretMode),
			ReversibleMemoryMap:  cfg.Guardrails.ReversibleMemoryMap,
			MaxRepairBufferBytes: int64(cfg.Guardrails.MaxRepairBufferBytes),
			TagLookaheadBytes:    int64(cfg.Guardrails.TagLookaheadBytes),
			RetryOnMalformedTool: cfg.Guardrails.RetryOnMalformedTool,
		},
		Sandbox: controlapi.SandboxSettings{
			Mode:         controlapi.SandboxSettingsMode(cfg.Sandbox.Mode),
			Driver:       sandboxDriver,
			BwrapPath:    cfg.Sandbox.BwrapPath,
			DockerImage:  dockerImage,
			AllowNetwork: cfg.Sandbox.AllowNetwork,
			ExtraDirs:    configContextDirsToAPI(cfg.Sandbox.ExtraDirs),
		},
		WebSearch: &controlapi.WebSearchSettings{
			Enabled:       cfg.WebSearch.Enabled,
			Provider:      wsProvider,
			BaseUrl:       wsBaseURL,
			ApiKeyEnv:     wsAPIKeyEnv,
			MaxResults:    wsMaxResults,
			TimeoutMs:     wsTimeoutMS,
			FetchMaxBytes: wsFetchMaxBytes,
		},
		Budgets: controlapi.BudgetsSettings{
			PerSessionUsd:       cfg.Budgets.PerSessionUSD,
			DailyUsd:            cfg.Budgets.DailyUSD,
			MonthlyUsd:          cfg.Budgets.MonthlyUSD,
			PerSessionMaxTokens: cfg.Budgets.PerSessionMaxTokens,
			OnExceed:            controlapi.BudgetsSettingsOnExceed(onExceed),
		},
		McpServers:      servers,
		LaneCount:       int64(len(cfg.Lanes)),
		RouteCount:      int64(len(cfg.Routes)),
		PolicyRuleCount: int64(len(cfg.Policy.Rules)),
	}
}

func (s *Server) persistAndReloadLocked(next config.Config) error {
	if strings.TrimSpace(s.cfg.ConfigPath) != "" {
		saveCfg := next
		saveCfg.Server = s.persistedServerCfg
		if err := config.Save(s.cfg.ConfigPath, saveCfg); err != nil {
			return fmt.Errorf("save config: %w", err)
		}
	}
	if s.cfg.Gateway != nil {
		if err := s.cfg.Gateway.UpdateConfig(next); err != nil {
			return fmt.Errorf("reload gateway config: %w", err)
		}
	}
	if s.cfg.Runtime != nil {
		if err := s.cfg.Runtime.UpdateConfig(next); err != nil {
			return fmt.Errorf("reload runtime config: %w", err)
		}
	}
	s.liveCfg = next
	if s.cfg.Broker != nil {
		s.cfg.Broker.Publish("config.updated", "", "", "", map[string]any{
			"mcp_server_count":   len(next.MCPServers),
			"secret_mode":        next.Guardrails.SecretMode,
			"sandbox_mode":       next.Sandbox.Mode,
			"web_search_enabled": next.WebSearch.Enabled,
		})
	}
	return nil
}

func (s *Server) GetConfig(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.Lock()
	resp := s.configResponseLocked()
	s.cfgMu.Unlock()
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) UpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req controlapi.UpdateConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	next := s.liveCfg
	if req.Guardrails != nil {
		next.Guardrails.SecretMode = string(req.Guardrails.SecretMode)
		next.Guardrails.ReversibleMemoryMap = req.Guardrails.ReversibleMemoryMap
		next.Guardrails.MaxRepairBufferBytes = int(req.Guardrails.MaxRepairBufferBytes)
		next.Guardrails.TagLookaheadBytes = int(req.Guardrails.TagLookaheadBytes)
		next.Guardrails.RetryOnMalformedTool = req.Guardrails.RetryOnMalformedTool
	}
	if req.Sandbox != nil {
		next.Sandbox.Mode = string(req.Sandbox.Mode)
		if req.Sandbox.Driver != nil {
			next.Sandbox.Driver = strings.TrimSpace(string(*req.Sandbox.Driver))
		}
		next.Sandbox.BwrapPath = strings.TrimSpace(req.Sandbox.BwrapPath)
		if req.Sandbox.DockerImage != nil {
			next.Sandbox.DockerImage = strings.TrimSpace(*req.Sandbox.DockerImage)
		}
		next.Sandbox.AllowNetwork = req.Sandbox.AllowNetwork
		if req.Sandbox.ExtraDirs != nil {
			extraDirs, err := apiContextDirsToConfig(req.Sandbox.ExtraDirs)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_context_dir", err.Error())
				return
			}
			next.Sandbox.ExtraDirs = extraDirs
		}
	}
	if req.WebSearch != nil {
		next.WebSearch.Enabled = req.WebSearch.Enabled
		if req.WebSearch.Provider != nil {
			next.WebSearch.Provider = strings.ToLower(strings.TrimSpace(string(*req.WebSearch.Provider)))
		} else {
			next.WebSearch.Provider = ""
		}
		if req.WebSearch.BaseUrl != nil {
			next.WebSearch.BaseURL = strings.TrimSpace(*req.WebSearch.BaseUrl)
		}
		if req.WebSearch.ApiKeyEnv != nil {
			next.WebSearch.APIKeyEnv = strings.TrimSpace(*req.WebSearch.ApiKeyEnv)
		}
		next.WebSearch.MaxResults = int(req.WebSearch.MaxResults)
		next.WebSearch.Timeout = time.Duration(req.WebSearch.TimeoutMs) * time.Millisecond
		next.WebSearch.FetchMaxBytes = int(req.WebSearch.FetchMaxBytes)
	}
	if req.Budgets != nil {
		next.Budgets.PerSessionUSD = req.Budgets.PerSessionUsd
		next.Budgets.DailyUSD = req.Budgets.DailyUsd
		next.Budgets.MonthlyUSD = req.Budgets.MonthlyUsd
		next.Budgets.PerSessionMaxTokens = req.Budgets.PerSessionMaxTokens
		next.Budgets.OnExceed = string(req.Budgets.OnExceed)
	}
	if req.McpServers != nil {
		existingByName := make(map[string]config.MCPServerConfig, len(s.liveCfg.MCPServers))
		for _, m := range s.liveCfg.MCPServers {
			existingByName[strings.ToLower(m.Name)] = m
		}
		updated := make([]config.MCPServerConfig, 0, len(*req.McpServers))
		for _, spec := range *req.McpServers {
			var prevPtr *config.MCPServerConfig
			if prev, ok := existingByName[strings.ToLower(strings.TrimSpace(spec.Name))]; ok {
				cp := prev
				prevPtr = &cp
			}
			updated = append(updated, apiToMCPServer(spec, prevPtr))
		}
		next.MCPServers = updated
	}
	if err := config.Validate(next); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	if err := s.persistAndReloadLocked(next); err != nil {
		writeError(w, http.StatusInternalServerError, "config_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.configResponseLocked())
}

func (s *Server) ListMCPServers(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.Lock()
	servers := make([]controlapi.MCPServerSpec, 0, len(s.liveCfg.MCPServers))
	for _, m := range s.liveCfg.MCPServers {
		servers = append(servers, mcpServerToAPI(m))
	}
	s.cfgMu.Unlock()
	writeJSON(w, http.StatusOK, controlapi.MCPServerListResponse{Servers: servers})
}

func (s *Server) UpsertMCPServer(w http.ResponseWriter, r *http.Request) {
	var spec controlapi.MCPServerSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	next := s.liveCfg
	next.MCPServers = append([]config.MCPServerConfig{}, s.liveCfg.MCPServers...)
	targetIdx := -1
	var existingPtr *config.MCPServerConfig
	for i, m := range next.MCPServers {
		if strings.EqualFold(m.Name, strings.TrimSpace(spec.Name)) {
			targetIdx = i
			cp := m
			existingPtr = &cp
			break
		}
	}
	entry := apiToMCPServer(spec, existingPtr)
	if targetIdx >= 0 {
		next.MCPServers[targetIdx] = entry
	} else {
		next.MCPServers = append(next.MCPServers, entry)
	}
	if err := config.Validate(next); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	if err := s.persistAndReloadLocked(next); err != nil {
		writeError(w, http.StatusInternalServerError, "config_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mcpServerToAPI(entry))
}

func (s *Server) DeleteMCPServer(w http.ResponseWriter, _ *http.Request, name string) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	found := false
	filtered := make([]config.MCPServerConfig, 0, len(s.liveCfg.MCPServers))
	for _, m := range s.liveCfg.MCPServers {
		if strings.EqualFold(m.Name, strings.TrimSpace(name)) {
			found = true
			continue
		}
		filtered = append(filtered, m)
	}
	if !found {
		writeError(w, http.StatusNotFound, "mcp_server_not_found", fmt.Sprintf("mcp server %q not found", name))
		return
	}
	next := s.liveCfg
	next.MCPServers = filtered
	if err := config.Validate(next); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	if err := s.persistAndReloadLocked(next); err != nil {
		writeError(w, http.StatusInternalServerError, "config_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, controlapi.DeleteMCPServerResponse{Name: name, Deleted: true})
}

func (s *Server) TestMCPServer(w http.ResponseWriter, r *http.Request, name string) {
	s.cfgMu.Lock()
	var target *config.MCPServerConfig
	for _, m := range s.liveCfg.MCPServers {
		if strings.EqualFold(m.Name, strings.TrimSpace(name)) {
			cp := m
			target = &cp
			break
		}
	}
	s.cfgMu.Unlock()
	if target == nil {
		writeError(w, http.StatusNotFound, "mcp_server_not_found", fmt.Sprintf("mcp server %q not found", name))
		return
	}
	probe := tools.ProbeMCPServer(r.Context(), *target)
	writeJSON(w, http.StatusOK, probeToAPI(probe))
}

func (s *Server) DiscoverJetBrains(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.Lock()
	configured := append([]config.MCPServerConfig{}, s.liveCfg.MCPServers...)
	s.cfgMu.Unlock()

	found := tools.DiscoverJetBrainsIDEs(r.Context(), configured)
	out := make([]controlapi.JetBrainsCandidate, 0, len(found))
	for _, c := range found {
		var verPtr, errPtr *string
		if c.ServerVersion != "" {
			v := c.ServerVersion
			verPtr = &v
		}
		if c.Error != "" {
			v := c.Error
			errPtr = &v
		}
		out = append(out, controlapi.JetBrainsCandidate{
			Ide:               c.IDE,
			Name:              c.Name,
			Port:              int64(c.Port),
			Url:               c.URL,
			Transport:         c.Transport,
			Reachable:         c.Reachable,
			AlreadyConfigured: c.AlreadyConfigured,
			ToolCount:         int64(c.ToolCount),
			ServerVersion:     verPtr,
			Error:             errPtr,
		})
	}
	writeJSON(w, http.StatusOK, controlapi.JetBrainsDiscoverResponse{Ides: out})
}

func (s *Server) ConnectJetBrains(w http.ResponseWriter, r *http.Request) {
	var req controlapi.ConnectJetBrainsRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
	}
	toolPol := ""
	if req.ToolPolicy != nil {
		toolPol = string(*req.ToolPolicy)
	}
	entry, err := tools.JetBrainsMCPServerConfig(derefStr(req.Ide), derefStr(req.Url), derefStr(req.Name), toolPol)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	s.cfgMu.Lock()
	next := s.liveCfg
	next.MCPServers = append([]config.MCPServerConfig{}, s.liveCfg.MCPServers...)
	replaced := false
	for i, m := range next.MCPServers {
		if strings.EqualFold(m.Name, entry.Name) {
			entry.Env = m.Env
			entry.Headers = m.Headers
			next.MCPServers[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		next.MCPServers = append(next.MCPServers, entry)
	}
	if err := config.Validate(next); err != nil {
		s.cfgMu.Unlock()
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	if err := s.persistAndReloadLocked(next); err != nil {
		s.cfgMu.Unlock()
		writeError(w, http.StatusInternalServerError, "config_error", err.Error())
		return
	}
	s.cfgMu.Unlock()

	probe := tools.ProbeMCPServer(r.Context(), entry)
	writeJSON(w, http.StatusOK, controlapi.ConnectJetBrainsResponse{
		Server: mcpServerToAPI(entry),
		Probe:  probeToAPI(probe),
	})
}
