package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/control/controlapi"
	"github.com/ak/aid/backend/internal/store"
)

const Version = "0.1.0"

type ServerConfig struct {
	ProxyListen   string
	ControlSocket string
	Version       string
	Store         store.Store
	Broker        *EventBroker
}

type Server struct {
	cfg       ServerConfig
	startedAt time.Time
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
	return &Server{
		cfg:       cfg,
		startedAt: time.Now(),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	controlapi.HandlerFromMux(s, mux)
	mux.HandleFunc("GET /v1/events", s.handleEventsSSE)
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
		Lanes:           defaultLanes(),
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
		out = append(out, sessionToAPI(rec))
	}
	writeJSON(w, http.StatusOK, controlapi.SessionListResponse{Sessions: out})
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

	title := ""
	if req.Title != nil {
		title = *req.Title
	}
	policy := ""
	if req.PolicyProfile != nil {
		policy = *req.PolicyProfile
	}

	rec, err := s.cfg.Store.CreateSession(r.Context(), store.CreateSessionParams{
		ParentID:      req.ParentId,
		Title:         title,
		AgentName:     req.AgentName,
		WorkspaceRoot: req.WorkspaceRoot,
		PolicyProfile: policy,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", err.Error())
		return
	}

	s.cfg.Broker.Publish("session.created", "", rec.SessionID, "", map[string]any{
		"session_id":     rec.SessionID,
		"agent_name":     rec.AgentName,
		"workspace_root": rec.WorkspaceRoot,
		"policy_profile": rec.PolicyProfile,
		"title":          rec.Title,
	})

	writeJSON(w, http.StatusCreated, sessionToAPI(rec))
}

func (s *Server) ListLanes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, controlapi.LaneListResponse{Lanes: defaultLanes()})
}

func (s *Server) ListApprovals(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, controlapi.ApprovalListResponse{Approvals: []controlapi.ApprovalRequest{}})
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
	writeError(w, http.StatusNotFound, "approval_not_found", fmt.Sprintf("approval %q not found (HITL broker lands in M2)", approvalId))
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "response writer does not support flushing")
		return
	}

	var afterSeq uint64
	if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_after_seq", err.Error())
			return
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

func defaultLanes() []controlapi.LaneSummary {
	return []controlapi.LaneSummary{
		{Name: "local-gpu", Driver: "llamacpp", State: controlapi.Unconfigured},
		{Name: "lan-gpu", Driver: "llamacpp", State: controlapi.Unconfigured},
		{Name: "cloud-fast", Driver: "gemini", State: controlapi.Unconfigured},
		{Name: "cloud-frontier", Driver: "anthropic", State: controlapi.Unconfigured},
	}
}

func sessionToAPI(rec store.SessionRecord) controlapi.Session {
	return controlapi.Session{
		SessionId:     rec.SessionID,
		ParentId:      rec.ParentID,
		Title:         rec.Title,
		AgentName:     rec.AgentName,
		WorkspaceRoot: rec.WorkspaceRoot,
		PolicyProfile: rec.PolicyProfile,
		StateJson:     rec.StateJSON,
		CreatedAtNs:   rec.CreatedAtNS,
		UpdatedAtNs:   rec.UpdatedAtNS,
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
