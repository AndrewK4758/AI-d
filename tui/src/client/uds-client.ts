import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import type { components } from "./api.gen.js";

export type HealthResponse = components["schemas"]["HealthResponse"];
export type ContextDir = components["schemas"]["ContextDir"];
export type Session = components["schemas"]["Session"];
export type CreateSessionRequest = components["schemas"]["CreateSessionRequest"];
export type SessionListResponse = components["schemas"]["SessionListResponse"];
export type ProxyTrace = components["schemas"]["ProxyTrace"];
export type ProxyTraceListResponse = components["schemas"]["ProxyTraceListResponse"];
export type ProxyTraceDetail = components["schemas"]["ProxyTraceDetail"];
export type CassetteSummary = components["schemas"]["CassetteSummary"];
export type CassetteListResponse = components["schemas"]["CassetteListResponse"];
export type ReplayResult = components["schemas"]["ReplayResult"];
export type EventEnvelope = components["schemas"]["EventEnvelope"];
export type ApprovalRequest = components["schemas"]["ApprovalRequest"];
export type ApprovalListResponse = components["schemas"]["ApprovalListResponse"];
export type ApprovalDecisionRequest = components["schemas"]["ApprovalDecisionRequest"];
export type ApprovalDecisionResponse = components["schemas"]["ApprovalDecisionResponse"];
export type StartRunRequest = components["schemas"]["StartRunRequest"];
export type RunSummary = components["schemas"]["RunSummary"];
export type RunDetail = components["schemas"]["RunDetail"];
export type ForkSessionRequest = components["schemas"]["ForkSessionRequest"];
export type BudgetSummary = components["schemas"]["BudgetSummary"];
export type ApprovalAuditEntry = components["schemas"]["ApprovalAuditEntry"];
export type ApprovalAuditListResponse = components["schemas"]["ApprovalAuditListResponse"];
export type RunEvalRequest = components["schemas"]["RunEvalRequest"];
export type EvalGraderOutcome = components["schemas"]["EvalGraderOutcome"];
export type EvalModelSummary = components["schemas"]["EvalModelSummary"];
export type EvalCaseResult = components["schemas"]["EvalCaseResult"];
export type EvalRunSummary = components["schemas"]["EvalRunSummary"];
export type EvalRunListResponse = components["schemas"]["EvalRunListResponse"];
export type EvalRunDetail = components["schemas"]["EvalRunDetail"];
export type StepItem = components["schemas"]["StepItem"];
export type SteerRecord = components["schemas"]["SteerRecord"];
export type SteerRunRequest = components["schemas"]["SteerRunRequest"];
export type SteerRunResponse = components["schemas"]["SteerRunResponse"];
export type SessionQueueResponse = components["schemas"]["SessionQueueResponse"];
export type ClearQueueResponse = components["schemas"]["ClearQueueResponse"];
export type DeleteSessionResponse = components["schemas"]["DeleteSessionResponse"];
export type UpdateSessionRequest = components["schemas"]["UpdateSessionRequest"];
export type GenerationSettings = components["schemas"]["GenerationSettings"];
export type CompactSessionRequest = components["schemas"]["CompactSessionRequest"];
export type CompactSessionResponse = components["schemas"]["CompactSessionResponse"];
export type MCPServerSpec = components["schemas"]["MCPServerSpec"];
export type MCPServerListResponse = components["schemas"]["MCPServerListResponse"];
export type DeleteMCPServerResponse = components["schemas"]["DeleteMCPServerResponse"];
export type MCPProbeResult = components["schemas"]["MCPProbeResult"];
export type JetBrainsCandidate = components["schemas"]["JetBrainsCandidate"];
export type JetBrainsDiscoverResponse = components["schemas"]["JetBrainsDiscoverResponse"];
export type ConnectJetBrainsRequest = components["schemas"]["ConnectJetBrainsRequest"];
export type ConnectJetBrainsResponse = components["schemas"]["ConnectJetBrainsResponse"];
export type GuardrailsSettings = components["schemas"]["GuardrailsSettings"];
export type SandboxSettings = components["schemas"]["SandboxSettings"];
export type WebSearchSettings = components["schemas"]["WebSearchSettings"];
export type BudgetsSettings = components["schemas"]["BudgetsSettings"];
export type ConfigResponse = components["schemas"]["ConfigResponse"];
export type UpdateConfigRequest = components["schemas"]["UpdateConfigRequest"];
export type SessionTurn = components["schemas"]["SessionTurn"];
export type SessionSnapshotResponse = components["schemas"]["SessionSnapshotResponse"];
export type SessionExportEvent = components["schemas"]["SessionExportEvent"];
export type SessionExportArtifact = components["schemas"]["SessionExportArtifact"];
export type SessionExportResponse = components["schemas"]["SessionExportResponse"];

export interface ProxyModelInfo {
  id: string;
  loaded: boolean;
  contextWindow?: number;
  vision?: boolean;
  tools?: boolean;
  embedding?: boolean;
}

export function listProxyModels(proxyListen: string, timeoutMs = 1500): Promise<ProxyModelInfo[]> {
  return new Promise((resolve) => {
    const trimmed = proxyListen.trim();
    if (!trimmed) {
      resolve([]);
      return;
    }
    // noinspection HttpUrlsUsage
    const url = trimmed.startsWith("http://") || trimmed.startsWith("https://")
      ? `${trimmed.replace(/\/+$/, "")}/v1/models`
      // noinspection HttpUrlsUsage
      : `http://${trimmed}/v1/models`;
    let settled = false;
    const done = (models: ProxyModelInfo[]) => {
      if (!settled) {
        settled = true;
        resolve(models);
      }
    };
    let req: http.ClientRequest;
    try {
      req = http.get(url, { timeout: timeoutMs }, (res) => {
        if ((res.statusCode ?? 0) !== 200) {
          res.resume();
          done([]);
          return;
        }
        const chunks: Buffer[] = [];
        res.on("data", (chunk: Buffer) => chunks.push(chunk));
        res.on("end", () => {
          try {
            const parsed = JSON.parse(Buffer.concat(chunks).toString("utf8")) as {
              data?: Array<{
                id?: string;
                context_window?: number;
                context_length?: number;
                capabilities?: { vision?: boolean; function_calling?: boolean };
                meta?: { llamaswap?: { n_ctx?: number } };
                status?: { value?: string };
              }>;
            };
            const list: ProxyModelInfo[] = (parsed.data ?? [])
              .filter((item): item is typeof item & { id: string } => typeof item?.id === "string" && item.id.length > 0)
              .map((item) => {
                const ctx = item.context_window ?? item.context_length ?? item.meta?.llamaswap?.n_ctx;
                return {
                  id: item.id,
                  loaded: item.status?.value === "loaded",
                  contextWindow: typeof ctx === "number" && ctx > 0 ? ctx : undefined,
                  vision: Boolean(item.capabilities?.vision),
                  tools: Boolean(item.capabilities?.function_calling),
                  embedding: item.id.toLowerCase().includes("embed"),
                };
              });
            list.sort((a, b) => {
              const rank = (m: ProxyModelInfo) => (m.embedding ? 2 : m.loaded ? 0 : 1);
              const d = rank(a) - rank(b);
              return d !== 0 ? d : a.id.localeCompare(b.id);
            });
            done(list);
          } catch {
            done([]);
          }
        });
        res.on("error", () => done([]));
      });
    } catch {
      done([]);
      return;
    }
    req.on("timeout", () => {
      req.destroy();
      done([]);
    });
    req.on("error", () => done([]));
  });
}

export interface EnsureDaemonOptions {
  socketPath: string;
  dbPath: string;
  daemonBin: string;
  proxyListen?: string;
  cassettesDir?: string;
  suitesDir?: string;
  configPath?: string;
  timeoutMs?: number;
}

export function defaultSocketPath(): string {
  if (process.env.AID_SOCKET) {
    return process.env.AID_SOCKET;
  }
  if (process.env.XDG_RUNTIME_DIR) {
    return path.join(process.env.XDG_RUNTIME_DIR, "aid", "daemon.sock");
  }
  const uid = typeof process.getuid === "function" ? process.getuid() : 0;
  return path.join(os.tmpdir(), `aid-${uid}`, "daemon.sock");
}

export function defaultDBPath(): string {
  if (process.env.AID_DB) {
    return process.env.AID_DB;
  }
  if (process.env.XDG_DATA_HOME) {
    return path.join(process.env.XDG_DATA_HOME, "aid", "state.db");
  }
  return path.join(os.homedir(), ".local", "share", "aid", "state.db");
}

export function resolveDaemonBin(): string {
  const raw = process.env.AID_DAEMON_BIN;
  if (!raw) {
    return "aidd";
  }
  if (path.isAbsolute(raw) || fs.existsSync(raw)) {
    return path.resolve(raw);
  }
  for (const base of [process.env.JS_BINARY__RUNFILES, process.env.RUNFILES_DIR]) {
    if (!base) continue;
    const candidate = path.join(base, "_main", raw);
    if (fs.existsSync(candidate)) {
      return candidate;
    }
    const direct = path.join(base, raw);
    if (fs.existsSync(direct)) {
      return direct;
    }
  }
  return path.resolve(raw);
}

function unixRequest<T>(
  socketPath: string,
  method: string,
  reqPath: string,
  body?: unknown,
  timeoutMs = 2000,
): Promise<{ status: number; data: T }> {
  return new Promise((resolve, reject) => {
    const payload = body === undefined ? undefined : Buffer.from(JSON.stringify(body), "utf8");
    const req = http.request(
      {
        socketPath,
        method,
        path: reqPath,
        timeout: timeoutMs,
        headers: payload
          ? {
              "content-type": "application/json",
              "content-length": payload.byteLength,
            }
          : undefined,
      },
      (res) => {
        const chunks: Buffer[] = [];
        res.on("data", (chunk: Buffer) => chunks.push(chunk));
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          try {
            const parsed = JSON.parse(text) as T;
            resolve({ status: res.statusCode ?? 0, data: parsed });
          } catch (err) {
            if ((res.statusCode ?? 0) >= 400) {
              const detail = text.trim();
              reject(new Error(`HTTP ${res.statusCode} from ${method} ${reqPath}${detail ? `: ${detail}` : ""}`));
              return;
            }
            reject(new Error(`Invalid JSON from ${method} ${reqPath} (status ${res.statusCode}): ${String(err)}`));
          }
        });
      },
    );
    req.on("timeout", () => req.destroy(new Error(`Timeout calling ${method} ${reqPath}`)));
    req.on("error", reject);
    if (payload) {
      req.write(payload);
    }
    req.end();
  });
}

export async function fetchHealth(socketPath: string): Promise<HealthResponse> {
  const { status, data } = await unixRequest<HealthResponse>(socketPath, "GET", "/healthz");
  if (status !== 200) {
    throw new Error(`GET /healthz returned HTTP ${status}`);
  }
  return data;
}

export async function listSessions(socketPath: string): Promise<Session[]> {
  const { status, data } = await unixRequest<SessionListResponse>(socketPath, "GET", "/v1/sessions");
  if (status !== 200) {
    throw new Error(`GET /v1/sessions returned HTTP ${status}`);
  }
  return data.sessions;
}

export async function createSession(
  socketPath: string,
  body: CreateSessionRequest,
): Promise<Session> {
  const { status, data } = await unixRequest<Session>(socketPath, "POST", "/v1/sessions", body);
  if (status !== 201) {
    throw new Error(`POST /v1/sessions returned HTTP ${status}`);
  }
  return data;
}

export async function listTraces(socketPath: string, limit = 100): Promise<ProxyTrace[]> {
  const { status, data } = await unixRequest<ProxyTraceListResponse>(
    socketPath,
    "GET",
    `/v1/traces?limit=${encodeURIComponent(String(limit))}`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/traces returned HTTP ${status}`);
  }
  return data.traces;
}

export async function getTrace(socketPath: string, traceId: string): Promise<ProxyTraceDetail> {
  const { status, data } = await unixRequest<ProxyTraceDetail>(
    socketPath,
    "GET",
    `/v1/traces/${encodeURIComponent(traceId)}`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/traces/${traceId} returned HTTP ${status}`);
  }
  return data;
}

export async function listCassettes(socketPath: string): Promise<CassetteSummary[]> {
  const { status, data } = await unixRequest<CassetteListResponse>(socketPath, "GET", "/v1/cassettes");
  if (status !== 200) {
    throw new Error(`GET /v1/cassettes returned HTTP ${status}`);
  }
  return data.cassettes;
}

export async function saveCassette(socketPath: string, traceId: string): Promise<CassetteSummary> {
  const { status, data } = await unixRequest<CassetteSummary>(socketPath, "POST", "/v1/cassettes", {
    trace_id: traceId,
  });
  if (status !== 201) {
    throw new Error(`POST /v1/cassettes returned HTTP ${status}`);
  }
  return data;
}

export async function replayCassette(
  socketPath: string,
  cassetteSha: string,
  mode: "replay" | "live" = "replay",
  targetModel?: string,
): Promise<ReplayResult> {
  const { status, data } = await unixRequest<ReplayResult>(
    socketPath,
    "POST",
    `/v1/cassettes/${encodeURIComponent(cassetteSha)}/replay`,
    { mode, target_model: targetModel },
    10000,
  );
  if (status !== 200) {
    throw new Error(`POST /v1/cassettes/${cassetteSha}/replay returned HTTP ${status}`);
  }
  return data;
}

export async function startRun(
  socketPath: string,
  body: StartRunRequest,
): Promise<RunSummary> {
  const { status, data } = await unixRequest<RunSummary>(socketPath, "POST", "/v1/runs", body, 10000);
  if (status !== 201) {
    throw new Error(`POST /v1/runs returned HTTP ${status}`);
  }
  return data;
}

export async function getRun(socketPath: string, runId: string): Promise<RunDetail> {
  const { status, data } = await unixRequest<RunDetail>(
    socketPath,
    "GET",
    `/v1/runs/${encodeURIComponent(runId)}`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/runs/${runId} returned HTTP ${status}`);
  }
  return data;
}

export async function cancelRun(socketPath: string, runId: string): Promise<RunSummary> {
  const { status, data } = await unixRequest<RunSummary>(
    socketPath,
    "POST",
    `/v1/runs/${encodeURIComponent(runId)}/cancel`,
  );
  if (status !== 200) {
    throw new Error(`POST /v1/runs/${runId}/cancel returned HTTP ${status}`);
  }
  return data;
}

export async function steerRun(
  socketPath: string,
  runId: string,
  message: string,
  mode: "inject" | "interrupt" = "inject",
): Promise<SteerRunResponse> {
  const { status, data } = await unixRequest<SteerRunResponse>(
    socketPath,
    "POST",
    `/v1/runs/${encodeURIComponent(runId)}/steer`,
    { message, mode },
  );
  if (status !== 200) {
    throw new Error(`POST /v1/runs/${runId}/steer returned HTTP ${status}`);
  }
  return data;
}

export async function getSessionQueue(
  socketPath: string,
  sessionId: string,
): Promise<SessionQueueResponse> {
  const { status, data } = await unixRequest<SessionQueueResponse>(
    socketPath,
    "GET",
    `/v1/sessions/${encodeURIComponent(sessionId)}/queue`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/sessions/${sessionId}/queue returned HTTP ${status}`);
  }
  return data;
}

export async function getSessionSnapshot(
  socketPath: string,
  sessionId: string,
): Promise<SessionSnapshotResponse> {
  const { status, data } = await unixRequest<SessionSnapshotResponse>(
    socketPath,
    "GET",
    `/v1/sessions/${encodeURIComponent(sessionId)}/snapshot`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/sessions/${sessionId}/snapshot returned HTTP ${status}`);
  }
  return data;
}

export async function exportSession(
  socketPath: string,
  sessionId: string,
): Promise<SessionExportResponse> {
  const { status, data } = await unixRequest<SessionExportResponse>(
    socketPath,
    "GET",
    `/v1/sessions/${encodeURIComponent(sessionId)}/export`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/sessions/${sessionId}/export returned HTTP ${status}`);
  }
  return data;
}

export async function clearSessionQueue(
  socketPath: string,
  sessionId: string,
): Promise<ClearQueueResponse> {
  const { status, data } = await unixRequest<ClearQueueResponse>(
    socketPath,
    "DELETE",
    `/v1/sessions/${encodeURIComponent(sessionId)}/queue`,
  );
  if (status !== 200) {
    throw new Error(`DELETE /v1/sessions/${sessionId}/queue returned HTTP ${status}`);
  }
  return data;
}

export async function listApprovals(socketPath: string): Promise<ApprovalRequest[]> {
  const { status, data } = await unixRequest<ApprovalListResponse>(socketPath, "GET", "/v1/approvals");
  if (status !== 200) {
    throw new Error(`GET /v1/approvals returned HTTP ${status}`);
  }
  return data.approvals;
}

export async function decideApproval(
  socketPath: string,
  approvalId: string,
  decision: "approve_once" | "approve_session" | "deny",
  reason?: string,
): Promise<ApprovalDecisionResponse> {
  const body: ApprovalDecisionRequest = reason ? { decision, reason } : { decision };
  const { status, data } = await unixRequest<ApprovalDecisionResponse>(
    socketPath,
    "POST",
    `/v1/approvals/${encodeURIComponent(approvalId)}`,
    body,
  );
  if (status !== 200) {
    throw new Error(`POST /v1/approvals/${approvalId} returned HTTP ${status}`);
  }
  return data;
}

export async function forkSession(
  socketPath: string,
  sessionId: string,
  title?: string,
): Promise<Session> {
  const body: ForkSessionRequest = title ? { title } : {};
  const { status, data } = await unixRequest<Session>(
    socketPath,
    "POST",
    `/v1/sessions/${encodeURIComponent(sessionId)}/fork`,
    body,
  );
  if (status !== 201) {
    throw new Error(`POST /v1/sessions/${sessionId}/fork returned HTTP ${status}`);
  }
  return data;
}

export async function deleteSession(
  socketPath: string,
  sessionId: string,
): Promise<DeleteSessionResponse> {
  const { status, data } = await unixRequest<DeleteSessionResponse>(
    socketPath,
    "DELETE",
    `/v1/sessions/${encodeURIComponent(sessionId)}`,
  );
  if (status !== 200) {
    throw new Error(`DELETE /v1/sessions/${sessionId} returned HTTP ${status}`);
  }
  return data;
}

export async function updateSession(
  socketPath: string,
  sessionId: string,
  req: UpdateSessionRequest,
): Promise<Session> {
  const { status, data } = await unixRequest<Session>(
    socketPath,
    "PATCH",
    `/v1/sessions/${encodeURIComponent(sessionId)}`,
    req,
  );
  if (status !== 200) {
    throw new Error(`PATCH /v1/sessions/${sessionId} returned HTTP ${status}`);
  }
  return data;
}

export async function compactSession(
  socketPath: string,
  sessionId: string,
  req: CompactSessionRequest = {},
): Promise<CompactSessionResponse> {
  const { status, data } = await unixRequest<CompactSessionResponse>(
    socketPath,
    "POST",
    `/v1/sessions/${encodeURIComponent(sessionId)}/compact`,
    req,
    30000,
  );
  if (status !== 200) {
    throw new Error(`POST /v1/sessions/${sessionId}/compact returned HTTP ${status}`);
  }
  return data;
}

export async function getBudgets(
  socketPath: string,
  sessionId?: string,
): Promise<BudgetSummary> {
  const qs = sessionId ? `?session_id=${encodeURIComponent(sessionId)}` : "";
  const { status, data } = await unixRequest<BudgetSummary>(socketPath, "GET", `/v1/budgets${qs}`);
  if (status !== 200) {
    throw new Error(`GET /v1/budgets returned HTTP ${status}`);
  }
  return data;
}

export async function listApprovalAudit(
  socketPath: string,
  sessionId?: string,
): Promise<ApprovalAuditEntry[]> {
  const qs = sessionId ? `?session_id=${encodeURIComponent(sessionId)}` : "";
  const { status, data } = await unixRequest<ApprovalAuditListResponse>(
    socketPath,
    "GET",
    `/v1/approvals/audit${qs}`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/approvals/audit returned HTTP ${status}`);
  }
  return data.entries;
}

export async function listEvals(socketPath: string): Promise<EvalRunSummary[]> {
  const { status, data } = await unixRequest<EvalRunListResponse>(socketPath, "GET", "/v1/evals");
  if (status !== 200) {
    throw new Error(`GET /v1/evals returned HTTP ${status}`);
  }
  return data.runs;
}

export async function runEval(
  socketPath: string,
  body: RunEvalRequest,
): Promise<EvalRunDetail> {
  const { status, data } = await unixRequest<EvalRunDetail>(socketPath, "POST", "/v1/evals/run", body, 30000);
  if (status !== 201) {
    throw new Error(`POST /v1/evals/run returned HTTP ${status}`);
  }
  return data;
}

export async function getEval(socketPath: string, evalRunId: string): Promise<EvalRunDetail> {
  const { status, data } = await unixRequest<EvalRunDetail>(
    socketPath,
    "GET",
    `/v1/evals/${encodeURIComponent(evalRunId)}`,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/evals/${evalRunId} returned HTTP ${status}`);
  }
  return data;
}

export async function getConfig(socketPath: string): Promise<ConfigResponse> {
  const { status, data } = await unixRequest<ConfigResponse>(socketPath, "GET", "/v1/config");
  if (status !== 200) {
    throw new Error(`GET /v1/config returned HTTP ${status}`);
  }
  return data;
}

export async function updateConfig(
  socketPath: string,
  body: UpdateConfigRequest,
): Promise<ConfigResponse> {
  const { status, data } = await unixRequest<ConfigResponse>(socketPath, "PUT", "/v1/config", body);
  if (status !== 200) {
    throw new Error(`PUT /v1/config returned HTTP ${status}`);
  }
  return data;
}

export async function listMCPServers(socketPath: string): Promise<MCPServerSpec[]> {
  const { status, data } = await unixRequest<MCPServerListResponse>(socketPath, "GET", "/v1/mcp/servers");
  if (status !== 200) {
    throw new Error(`GET /v1/mcp/servers returned HTTP ${status}`);
  }
  return data.servers;
}

export async function upsertMCPServer(
  socketPath: string,
  body: MCPServerSpec,
): Promise<MCPServerSpec> {
  const { status, data } = await unixRequest<MCPServerSpec>(socketPath, "POST", "/v1/mcp/servers", body);
  if (status !== 200) {
    throw new Error(`POST /v1/mcp/servers returned HTTP ${status}`);
  }
  return data;
}

export async function deleteMCPServer(
  socketPath: string,
  name: string,
): Promise<DeleteMCPServerResponse> {
  const { status, data } = await unixRequest<DeleteMCPServerResponse>(
    socketPath,
    "DELETE",
    `/v1/mcp/servers/${encodeURIComponent(name)}`,
  );
  if (status !== 200) {
    throw new Error(`DELETE /v1/mcp/servers/${name} returned HTTP ${status}`);
  }
  return data;
}

export async function testMCPServer(
  socketPath: string,
  name: string,
): Promise<MCPProbeResult> {
  const { status, data } = await unixRequest<MCPProbeResult>(
    socketPath,
    "POST",
    `/v1/mcp/servers/${encodeURIComponent(name)}/test`,
    {},
    10000,
  );
  if (status !== 200) {
    throw new Error(`POST /v1/mcp/servers/${name}/test returned HTTP ${status}`);
  }
  return data;
}

export async function discoverJetBrains(socketPath: string): Promise<JetBrainsCandidate[]> {
  const { status, data } = await unixRequest<JetBrainsDiscoverResponse>(
    socketPath,
    "GET",
    "/v1/mcp/jetbrains/discover",
    undefined,
    10000,
  );
  if (status !== 200) {
    throw new Error(`GET /v1/mcp/jetbrains/discover returned HTTP ${status}`);
  }
  return data.ides;
}

export async function connectJetBrains(
  socketPath: string,
  body: ConnectJetBrainsRequest = {},
): Promise<ConnectJetBrainsResponse> {
  const { status, data } = await unixRequest<ConnectJetBrainsResponse>(
    socketPath,
    "POST",
    "/v1/mcp/jetbrains/connect",
    body,
    10000,
  );
  if (status !== 200) {
    throw new Error(`POST /v1/mcp/jetbrains/connect returned HTTP ${status}`);
  }
  return data;
}

export function subscribeEvents(
  socketPath: string,
  afterSeq: number,
  onEvent: (ev: EventEnvelope) => void,
  topics?: string[],
): () => void {
  const qs = new URLSearchParams({ after_seq: String(afterSeq) });
  if (topics && topics.length > 0) {
    qs.set("topics", topics.join(","));
  }
  let closed = false;
  const req = http.request(
    {
      socketPath,
      method: "GET",
      path: `/v1/events?${qs.toString()}`,
      headers: { Accept: "text/event-stream" },
    },
    (res) => {
      let buf = "";
      res.setEncoding("utf8");
      res.on("data", (chunk: string) => {
        if (closed) return;
        buf += chunk;
        let idx = buf.indexOf("\n\n");
        while (idx !== -1) {
          const frame = buf.slice(0, idx);
          buf = buf.slice(idx + 2);
          for (const line of frame.split("\n")) {
            if (line.startsWith("data: ")) {
              try {
                onEvent(JSON.parse(line.slice(6)) as EventEnvelope);
              } catch {
                // Ignore malformed partial frame.
              }
            }
          }
          idx = buf.indexOf("\n\n");
        }
      });
    },
  );
  req.on("error", () => {
    // Caller may detach or daemon may restart; ignore quiet errors on abort.
  });
  req.end();
  return () => {
    closed = true;
    req.destroy();
  };
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

export async function ensureDaemon(options: EnsureDaemonOptions): Promise<HealthResponse> {
  const {
    socketPath,
    dbPath,
    daemonBin,
    proxyListen,
    cassettesDir,
    suitesDir,
    configPath,
    timeoutMs = 5000,
  } = options;

  try {
    const health = await fetchHealth(socketPath);
    let restart = false;
    try {
      const st = fs.statSync(daemonBin);
      const startedAtMs = Date.now() - Number(health.uptime_ms);
      const pid = Number(health.pid);
      if (Number.isFinite(startedAtMs) && Number.isFinite(pid) && pid > 0 && st.mtimeMs > startedAtMs + 1000) {
        let isAidd = true;
        try {
          const comm = fs.readFileSync(`/proc/${pid}/comm`, "utf8").trim();
          if (!comm.startsWith("aidd")) {
            isAidd = false;
          }
        } catch {
          // /proc/<pid>/comm unreadable (non-Linux or already exited).
        }
        if (isAidd) {
          restart = true;
          try {
            process.kill(pid, "SIGTERM");
          } catch {
            // Daemon already exited.
          }
          const stopDeadline = Date.now() + 2000;
          while (Date.now() < stopDeadline) {
            let alive = false;
            try {
              process.kill(pid, 0);
              alive = true;
            } catch {
              alive = false;
            }
            if (!alive && !fs.existsSync(socketPath)) {
              break;
            }
            await sleep(15);
          }
        }
      }
    } catch {
      // Unable to stat daemonBin; keep using the healthy running daemon.
    }
    if (!restart) {
      return health;
    }
  } catch {
    // Daemon not reachable; spawn detached and wait for readiness.
  }

  const args = ["serve", "--daemon", "--socket", socketPath, "--db", dbPath];
  if (proxyListen) {
    args.push("--proxy-listen", proxyListen);
  }
  if (cassettesDir) {
    args.push("--cassettes-dir", cassettesDir);
  }
  if (suitesDir) {
    args.push("--suites-dir", suitesDir);
  }
  if (configPath) {
    args.push("--config", configPath);
  }
  const child = spawn(daemonBin, args, {
    detached: true,
    stdio: "ignore",
  });
  child.unref();

  const deadline = Date.now() + timeoutMs;
  let lastErr: unknown;
  while (Date.now() < deadline) {
    await sleep(15);
    try {
      return await fetchHealth(socketPath);
    } catch (err) {
      lastErr = err;
    }
  }
  throw new Error(`Timed out waiting for aidd at ${socketPath}: ${String(lastErr)}`);
}
