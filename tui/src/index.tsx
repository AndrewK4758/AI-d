import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { render } from "ink";
import React, { useCallback, useEffect, useRef, useState } from "react";
import { EventCoalescer } from "./client/coalescer.js";
import {
  cancelRun,
  clearSessionQueue,
  compactSession,
  connectJetBrains,
  decideApproval,
  defaultDBPath,
  defaultSocketPath,
  deleteMCPServer,
  deleteSession,
  discoverJetBrains,
  ensureDaemon,
  exportSession,
  forkSession,
  getBudgets,
  getConfig,
  getEval,
  getSessionQueue,
  getSessionSnapshot,
  getTrace,
  listApprovals,
  listEvals,
  listProxyModels,
  listSessions,
  listTraces,
  replayCassette,
  resolveDaemonBin,
  runEval,
  saveCassette,
  startRun,
  steerRun,
  subscribeEvents,
  testMCPServer,
  updateConfig,
  updateSession as updateSessionApi,
  upsertMCPServer,
  type ApprovalRequest,
  type BudgetSummary,
  type ConfigResponse,
  type ContextDir,
  type EvalRunDetail,
  type EvalRunSummary,
  type EventEnvelope,
  type GenerationSettings,
  type HealthResponse,
  type JetBrainsCandidate,
  type MCPProbeResult,
  type MCPServerSpec,
  type ProxyModelInfo,
  type ProxyTrace,
  type ProxyTraceDetail,
  type Session,
  type SteerRecord,
  type StepItem,
  type UpdateConfigRequest,
} from "./client/uds-client.js";
import {
  DEFAULT_SAMPLING_PREFS,
  loadUIState,
  saveUIState,
  type ModelSamplingPrefs,
  type TranscriptViewMode,
} from "./client/ui-store.js";
import type { PolicyProfile, QueuedRunView, TurnItem } from "./views/AgentWorkspace.js";
import { App, type Route, type SessionAgentState } from "./views/App.js";
import { detectKittyGraphics, type GraphicsMode } from "./views/kittyGraphics.js";
import type { IconStyle, ThemeId } from "./views/theme.js";

const SUBSCRIBED_TOPICS = [
  "session.created",
  "session.forked",
  "session.updated",
  "session.deleted",
  "proxy.trace.done",
  "run.queued",
  "run.queue.updated",
  "run.started",
  "run.thinking",
  "run.token",
  "run.tool.called",
  "run.tool.result",
  "run.steps.updated",
  "run.steered",
  "run.steer.applied",
  "run.approval.required",
  "run.approval.resolved",
  "run.completed",
  "run.failed",
  "run.cancelled",
  "run.compacted",
  "config.updated",
  "mcp.server.warning",
  "budget.warning",
  "budget.exceeded",
  "eval.progress",
  "eval.completed",
];

const PROFILE_ORDER: PolicyProfile[] = ["default-strict", "auto-edit", "plan-readonly"];
const DRAFT_KEY = "__draft__";

function parseFlag(args: string[], flag: string): string | undefined {
  for (let i = 0; i < args.length; i++) {
    const arg = args[i] ?? "";
    if (arg === flag && args[i + 1]) return args[i + 1];
    if (arg.startsWith(`${flag}=`)) return arg.slice(flag.length + 1);
  }
  return undefined;
}

function parseRepeatableFlag(args: string[], flag: string): string[] {
  const out: string[] = [];
  for (let i = 0; i < args.length; i++) {
    const arg = args[i] ?? "";
    if (arg === flag && args[i + 1]) {
      out.push(args[i + 1]!);
      i++;
    } else if (arg.startsWith(`${flag}=`)) {
      out.push(arg.slice(flag.length + 1));
    }
  }
  return out;
}

function validateLocalDir(raw: string, baseDir: string): { path?: string; error?: string } {
  const trimmed = raw.trim();
  if (!trimmed) return { error: "Directory path cannot be empty" };
  const expanded =
    trimmed === "~"
      ? os.homedir()
      : trimmed.startsWith("~/")
        ? path.join(os.homedir(), trimmed.slice(2))
        : trimmed;
  const resolved = path.isAbsolute(expanded)
    ? path.normalize(expanded)
    : path.resolve(baseDir || process.cwd(), expanded);
  const clean = resolved.length > 1 ? resolved.replace(/\/+$/, "") : resolved;
  if (clean === "/") return { error: "Filesystem root '/' is not allowed" };
  try {
    const st = fs.statSync(clean);
    if (!st.isDirectory()) return { error: `Not a directory: ${clean}` };
  } catch {
    return { error: `Directory not found: ${clean}` };
  }
  return { path: clean };
}

function parseDirFlagValue(raw: string, baseDir: string): ContextDir {
  const trimmed = raw.trim();
  let mode: "rw" | "ro" = "rw";
  let pathPart = trimmed;
  if (trimmed.endsWith(":ro")) {
    mode = "ro";
    pathPart = trimmed.slice(0, -3);
  } else if (trimmed.endsWith(":rw")) {
    mode = "rw";
    pathPart = trimmed.slice(0, -3);
  }
  const res = validateLocalDir(pathPart, baseDir);
  if (res.error || !res.path) {
    throw new Error(`--add-dir ${raw}: ${res.error ?? "invalid directory"}`);
  }
  return { path: res.path, mode };
}

function dedupDirs(dirs: ContextDir[]): ContextDir[] {
  const out: ContextDir[] = [];
  const idxByPath = new Map<string, number>();
  for (const d of dirs) {
    const existing = idxByPath.get(d.path);
    if (existing !== undefined) {
      out[existing] = { path: d.path, mode: d.mode === "ro" ? "ro" : "rw" };
    } else {
      idxByPath.set(d.path, out.length);
      out.push({ path: d.path, mode: d.mode === "ro" ? "ro" : "rw" });
    }
  }
  return out;
}

function emptySessionState(profile: PolicyProfile = "default-strict"): SessionAgentState {
  return {
    turns: [],
    activeThinking: "",
    activeText: "",
    activeStatus: "idle",
    pendingApproval: null,
    steps: [],
    steers: [],
    queuedRuns: [],
    compactedCount: 0,
    budgetSummary: "",
    policyProfile: profile,
  };
}

function approvalFromPayload(ev: EventEnvelope): ApprovalRequest {
  const p = ev.payload;
  const tierRaw = String(p.capability_tier ?? "unknown");
  const validTiers = new Set([
    "read_only",
    "workspace_write",
    "exec_shell",
    "network",
    "destructive",
    "unknown",
  ]);
  const tier = (validTiers.has(tierRaw) ? tierRaw : "unknown") as ApprovalRequest["capability_tier"];
  const diff = typeof p.diff_preview === "string" && p.diff_preview ? p.diff_preview : undefined;
  const exp = typeof p.expires_at_ns === "number" && p.expires_at_ns > 0 ? p.expires_at_ns : undefined;
  return {
    approval_id: String(p.approval_id ?? ""),
    session_id: String(p.session_id ?? ev.session_id ?? ""),
    tool_name: String(p.tool_name ?? ""),
    capability_tier: tier,
    args_summary: String(p.args_summary ?? ""),
    diff_preview: diff,
    sandbox_profile: String(p.sandbox_profile ?? "bwrap:strict:no-net"),
    status: "pending",
    created_at_ns: Number(p.created_at_ns ?? ev.ts_ns),
    expires_at_ns: exp,
  };
}

function normalizeProfile(raw?: string): PolicyProfile {
  if (raw === "auto-edit" || raw === "plan-readonly") return raw;
  return "default-strict";
}

function samplingToGenerationSettings(s: ModelSamplingPrefs): GenerationSettings {
  const out: GenerationSettings = {
    auto_compact: s.autoCompact,
    compact_threshold: s.compactThreshold,
  };
  if (s.temperature !== undefined) out.temperature = s.temperature;
  if (s.topP !== undefined) out.top_p = s.topP;
  if (s.topK !== undefined) out.top_k = s.topK;
  if (s.minP !== undefined) out.min_p = s.minP;
  if (s.repeatPenalty !== undefined) out.repeat_penalty = s.repeatPenalty;
  if (s.presencePenalty !== undefined) out.presence_penalty = s.presencePenalty;
  if (s.frequencyPenalty !== undefined) out.frequency_penalty = s.frequencyPenalty;
  if (s.maxTokens !== undefined) out.max_tokens = s.maxTokens;
  if (s.seed !== undefined) out.seed = s.seed;
  return out;
}

function formatCompactTokens(n: number): string {
  if (n >= 1024) return `${Math.round(n / 1024)}K`;
  return String(Math.max(0, Math.round(n)));
}

interface LiveShellProps {
  socketPath: string;
  workspaceRoot: string;
  initialContextDirs: ContextDir[];
  initialModel: string;
  initialModels: ProxyModelInfo[];
  initialHealth: HealthResponse;
  initialSessions: Session[];
  initialTraces: ProxyTrace[];
  initialApprovals: ApprovalRequest[];
  initialEvals: EvalRunSummary[];
  initialConfig: ConfigResponse | null;
  initialRoute: Route;
  initialTheme: ThemeId;
  initialIconStyle: IconStyle;
  initialGraphicsMode: GraphicsMode;
  initialTranscriptMode: TranscriptViewMode;
  initialSampling: ModelSamplingPrefs;
  graphicsSupported: boolean;
  graphicsReason: string;
  mouseEnabled: boolean;
  persistUI: boolean;
}

interface StatusState {
  text: string;
  severity: "info" | "error";
  kind: "reply" | "news";
  seq: number;
}

function LiveShell({
  socketPath,
  workspaceRoot,
  initialContextDirs,
  initialModel,
  initialModels,
  initialHealth,
  initialSessions,
  initialTraces,
  initialApprovals,
  initialEvals,
  initialConfig,
  initialRoute,
  initialTheme,
  initialIconStyle,
  initialGraphicsMode,
  initialTranscriptMode,
  initialSampling,
  graphicsSupported,
  graphicsReason,
  mouseEnabled,
  persistUI,
}: LiveShellProps): React.ReactElement {
  const [sessions, setSessions] = useState<Session[]>(initialSessions);
  const [traces, setTraces] = useState<ProxyTrace[]>(initialTraces);
  const [approvals, setApprovals] = useState<ApprovalRequest[]>(initialApprovals);
  const [evalRuns, setEvalRuns] = useState<EvalRunSummary[]>(initialEvals);
  const [activeEvalDetail, setActiveEvalDetail] = useState<EvalRunDetail | null>(null);
  const [detail, setDetail] = useState<ProxyTraceDetail | null>(null);
  const [models, setModels] = useState<ProxyModelInfo[]>(initialModels);
  const [activeModel, setActiveModel] = useState(initialModel);
  const [defaultWorkspace, setDefaultWorkspace] = useState(workspaceRoot);
  const [defaultContextDirs, setDefaultContextDirs] = useState<ContextDir[]>(initialContextDirs);
  const defaultWorkspaceRef = useRef(defaultWorkspace);
  defaultWorkspaceRef.current = defaultWorkspace;
  const defaultContextDirsRef = useRef(defaultContextDirs);
  defaultContextDirsRef.current = defaultContextDirs;
  const [homeReloading, setHomeReloading] = useState(false);
  const [homeLoadError, setHomeLoadError] = useState("");
  const [status, setStatus] = useState<StatusState>({ text: "", severity: "info", kind: "reply", seq: 0 });
  const [route, setRoute] = useState<Route>(initialRoute);
  const [forcedRoute, setForcedRoute] = useState<{ seq: number; route: Route } | null>(null);
  const [theme, setTheme] = useState<ThemeId>(initialTheme);
  const [iconStyle, setIconStyle] = useState<IconStyle>(initialIconStyle);
  const [graphicsMode, setGraphicsMode] = useState<GraphicsMode>(initialGraphicsMode);
  const [transcriptMode, setTranscriptMode] = useState<TranscriptViewMode>(initialTranscriptMode);
  const [sampling, setSampling] = useState<ModelSamplingPrefs>(initialSampling);
  const transcriptModeRef = useRef<TranscriptViewMode>(transcriptMode);
  transcriptModeRef.current = transcriptMode;
  const [daemonConfig, setDaemonConfig] = useState<ConfigResponse | null>(initialConfig);
  const [mcpProbes, setMcpProbes] = useState<Record<string, MCPProbeResult>>({});
  const [jetbrainsCandidates, setJetbrainsCandidates] = useState<JetBrainsCandidate[]>([]);
  const [jetbrainsDiscovering, setJetbrainsDiscovering] = useState(false);
  const samplingRef = useRef<ModelSamplingPrefs>(sampling);
  samplingRef.current = sampling;

  const [sessionStates, setSessionStates] = useState<Record<string, SessionAgentState>>(() => {
    const map: Record<string, SessionAgentState> = { [DRAFT_KEY]: emptySessionState() };
    for (const ap of initialApprovals) {
      map[ap.session_id] = {
        ...emptySessionState(),
        activeStatus: "waiting_approval",
        pendingApproval: ap,
      };
    }
    return map;
  });

  const sessionStatesRef = useRef(sessionStates);
  sessionStatesRef.current = sessionStates;
  const sessionsRef = useRef(sessions);
  sessionsRef.current = sessions;
  const runToSessionRef = useRef<Map<string, string>>(new Map());
  const pendingCancelKeysRef = useRef<Set<string>>(new Set());
  const cancelledRunsRef = useRef<Set<string>>(new Set());
  const routeRef = useRef<Route>(route);
  routeRef.current = route;
  const routeSeqRef = useRef(1);
  const injectSeqRef = useRef(1);
  const msgSeqRef = useRef(1);

  const pushRoute = useCallback((next: Route) => {
    setRoute(next);
    routeRef.current = next;
    setForcedRoute({ seq: routeSeqRef.current++, route: next });
  }, []);

  const markRunCancelled = useCallback((runId: string) => {
    const s = cancelledRunsRef.current;
    s.add(runId);
    if (s.size > 100) {
      const oldest = s.values().next().value;
      if (oldest) s.delete(oldest);
    }
  }, []);

  const emitStatus = useCallback((text: string, severity: "info" | "error" = "info", kind: "reply" | "news" = "reply") => {
    const seq = msgSeqRef.current++;
    setStatus({ text, severity, kind, seq });
  }, []);

  const updateSession = useCallback(
    (key: string, updater: (prev: SessionAgentState) => SessionAgentState) => {
      setSessionStates((prev) => {
        const cur = prev[key] ?? emptySessionState();
        return { ...prev, [key]: updater(cur) };
      });
    },
    [],
  );

  const finalizeLocalCancelled = useCallback((targetKey: string, runId?: string | null) => {
    if (runId) markRunCancelled(runId);
    updateSession(targetKey, (p) => {
      if (runId && p.activeRunId && p.activeRunId !== runId) {
        return p;
      }
      const hadStream = Boolean(p.activeText || p.activeThinking);
      const nextTurns = hadStream
        ? [
            ...p.turns,
            {
              id: `cancelled_${Date.now()}_${runId ?? targetKey}`,
              role: "assistant" as const,
              text: p.activeText ? `${p.activeText}\n\n*(stopped)*` : "*(stopped)*",
              thinking: p.activeThinking || undefined,
            },
          ]
        : p.turns;
      return {
        ...p,
        turns: nextTurns,
        activeText: "",
        activeThinking: "",
        activeStatus: "idle",
        activeRunId: null,
        activeStartedAtMs: undefined,
      };
    });
  }, [markRunCancelled, updateSession]);

  const formatBudget = (b: BudgetSummary): string =>
    `cost: $${b.session_usd.toFixed(2)} (day $${b.daily_usd.toFixed(2)})${b.exceeded ? " [CAP]" : ""}`;

  const refreshSessionsList = useCallback((quiet = false) => {
    if (!quiet) setHomeReloading(true);
    listSessions(socketPath)
      .then((list) => {
        setSessions(list);
        setHomeLoadError("");
      })
      .catch((err) => {
        const msg = `Couldn't refresh instances: ${String(err)}`;
        setHomeLoadError(msg);
        emitStatus(msg, "error", "news");
      })
      .finally(() => {
        if (!quiet) setHomeReloading(false);
      });
  }, [socketPath, emitStatus]);

  const hydrateSession = useCallback(
    (sessionId: string) => {
      getSessionSnapshot(socketPath, sessionId)
        .then((snap) => {
          const turns: TurnItem[] = snap.turns.map((t) => ({
            id: t.id,
            role: t.role,
            text: t.text,
            thinking: t.thinking,
            toolName: t.tool_name,
            toolArgs: t.tool_args,
            toolStatus: t.tool_status,
            createdAtMs: Math.floor(t.created_at_ns / 1_000_000),
          }));
          const activeRun = snap.active_run;
          if (activeRun) runToSessionRef.current.set(activeRun.run_id, sessionId);
          updateSession(sessionId, (prev) => ({
            ...prev,
            sessionId,
            title: snap.session.title || snap.session.last_prompt || prev.title,
            workspaceRoot: snap.session.workspace_root,
            contextDirs: snap.session.context_dirs ?? [],
            policyProfile: normalizeProfile(activeRun?.policy_profile ?? snap.session.policy_profile),
            modelOverride: activeRun?.model?.replace(/^aid\//, "") ?? prev.modelOverride,
            turns,
            activeRunId: activeRun?.run_id ?? null,
            activeStartedAtMs: activeRun ? Math.floor(activeRun.created_at_ns / 1_000_000) : undefined,
            activeThinking: activeRun?.thinking_text ?? "",
            activeText: activeRun?.response_text ?? "",
            activeStatus: snap.pending_approvals.length > 0 ? "waiting_approval" : (snap.session.status ?? "idle"),
            pendingApproval: snap.pending_approvals[0] ?? null,
            steps: activeRun?.steps ?? [],
            steers: activeRun?.steers ?? [],
            queuedRuns: snap.queued.map((q, idx) => ({
              run_id: q.run_id,
              prompt: q.run_id,
              queue_position: q.queue_position ?? idx + 1,
            })),
          }));
        })
        .catch((err) => {
          emitStatus(`Couldn't load session ${sessionId}: ${String(err)}`, "error", "news");
        });
    },
    [socketPath, updateSession, emitStatus],
  );

  // Hydrate initial session if restoring an agent route.
  useEffect(() => {
    if (initialRoute.page === "agent" && initialRoute.sessionId) {
      hydrateSession(initialRoute.sessionId);
    }
  }, []);

  const resolveKeyForEvent = (ev: EventEnvelope): string | null => {
    if (ev.session_id) return ev.session_id;
    if (ev.run_id && runToSessionRef.current.has(ev.run_id)) {
      return runToSessionRef.current.get(ev.run_id)!;
    }
    return routeRef.current.page === "agent" ? routeRef.current.sessionId ?? DRAFT_KEY : null;
  };

  useEffect(() => {
    const coalescer = new EventCoalescer<EventEnvelope>({
      intervalMs: 33,
      onBatch: (batch) => {
        let refreshTraces = false;
        let refreshSessions = false;
        let refreshApprovals = false;
        let refreshBudgets = false;
        let refreshEvals = false;

        for (const ev of batch) {
          const skey = resolveKeyForEvent(ev);
          switch (ev.topic) {
            case "session.created":
            case "session.forked":
              refreshSessions = true;
              break;
            case "session.updated":
              if (ev.session_id) {
                const sid = ev.session_id;
                const nextTitle = typeof ev.payload.title === "string" ? ev.payload.title : undefined;
                const nextWS = typeof ev.payload.workspace_root === "string" ? ev.payload.workspace_root : undefined;
                const hasDirs = "context_dirs" in ev.payload;
                const nextDirs = Array.isArray(ev.payload.context_dirs)
                  ? (ev.payload.context_dirs as ContextDir[])
                  : ev.payload.context_dirs === null
                    ? []
                    : undefined;
                setSessions((prev) =>
                  prev.map((s) =>
                    s.session_id === sid
                      ? {
                          ...s,
                          ...(nextTitle !== undefined ? { title: nextTitle } : {}),
                          ...(nextWS !== undefined ? { workspace_root: nextWS } : {}),
                          ...(hasDirs && nextDirs !== undefined ? { context_dirs: nextDirs } : {}),
                        }
                      : s,
                  ),
                );
                updateSession(sid, (p) => ({
                  ...p,
                  ...(nextTitle !== undefined ? { title: nextTitle } : {}),
                  ...(nextWS !== undefined ? { workspaceRoot: nextWS } : {}),
                  ...(hasDirs && nextDirs !== undefined ? { contextDirs: nextDirs } : {}),
                }));
              }
              refreshSessions = true;
              break;
            case "session.deleted":
              if (ev.session_id) {
                const delId = ev.session_id;
                setSessions((prev) => prev.filter((s) => s.session_id !== delId));
                setApprovals((prev) => prev.filter((a) => a.session_id !== delId));
                setSessionStates((prev) => {
                  if (!(delId in prev)) return prev;
                  const next = { ...prev };
                  delete next[delId];
                  sessionStatesRef.current = next;
                  return next;
                });
                if (routeRef.current.page === "agent" && routeRef.current.sessionId === delId) {
                  pushRoute({ page: "home" });
                }
              }
              refreshSessions = true;
              break;
            case "proxy.trace.done":
              refreshTraces = true;
              break;
            case "run.queued":
              if (ev.run_id && ev.session_id) runToSessionRef.current.set(ev.run_id, ev.session_id);
              refreshSessions = true;
              emitStatus(`Queued follow-up (#${String(ev.payload.queue_position ?? "?")})`);
              break;
            case "run.queue.updated":
              if (skey) {
                const rawQ = Array.isArray(ev.payload.queued) ? ev.payload.queued : [];
                const parsed: QueuedRunView[] = rawQ.map((item, idx) => {
                  const m = item as Record<string, unknown>;
                  return {
                    run_id: String(m.run_id ?? ""),
                    prompt: String(m.prompt ?? ""),
                    queue_position: Number(m.queue_position ?? idx + 1),
                  };
                });
                updateSession(skey, (p) => ({ ...p, queuedRuns: parsed }));
              }
              refreshSessions = true;
              break;
            case "run.started":
              if (ev.run_id && ev.session_id) runToSessionRef.current.set(ev.run_id, ev.session_id);
              if (skey) {
                const prompt = ev.payload.prompt ? String(ev.payload.prompt) : "";
                updateSession(skey, (p) => ({
                  ...p,
                  sessionId: ev.session_id ?? p.sessionId,
                  activeStatus: "running",
                  activeRunId: ev.run_id ?? p.activeRunId,
                  activeStartedAtMs: Date.now(),
                  activeThinking: "",
                  activeText: "",
                  steps: [],
                  steers: [],
                  turns: prompt
                    ? [
                        ...p.turns,
                        {
                          id: `run_${ev.seq}`,
                          role: "user",
                          text: prompt,
                          createdAtMs: Math.floor(ev.ts_ns / 1_000_000),
                        },
                      ]
                    : p.turns,
                }));
              }
              refreshSessions = true;
              break;
            case "run.thinking":
              if (ev.run_id && cancelledRunsRef.current.has(ev.run_id)) break;
              if (skey) {
                const delta = String(ev.payload.delta ?? "");
                if (delta) updateSession(skey, (p) => ({ ...p, activeThinking: p.activeThinking + delta }));
              }
              break;
            case "run.token":
              if (ev.run_id && cancelledRunsRef.current.has(ev.run_id)) break;
              if (skey) {
                const delta = String(ev.payload.delta ?? "");
                if (delta) updateSession(skey, (p) => ({ ...p, activeText: p.activeText + delta }));
              }
              break;
            case "run.tool.called":
              if (skey) {
                const tsMs = Math.floor(ev.ts_ns / 1_000_000);
                const toolName = String(ev.payload.tool_name ?? "");
                const tier = String(ev.payload.capability_tier ?? "unknown");
                const argsSummary = String(ev.payload.args_summary ?? "");
                updateSession(skey, (p) => {
                  const flushed: TurnItem[] =
                    p.activeThinking || p.activeText
                      ? [
                          {
                            id: `asst_pre_${ev.seq}`,
                            role: "assistant",
                            text: p.activeText,
                            thinking: p.activeThinking || undefined,
                            createdAtMs: tsMs,
                          },
                        ]
                      : [];
                  return {
                    ...p,
                    activeThinking: "",
                    activeText: "",
                    turns: [
                      ...p.turns,
                      ...flushed,
                      {
                        id: `tool_call_${ev.seq}`,
                        role: "tool",
                        text: `${toolName} [${tier}] ${argsSummary}`,
                        toolName,
                        toolArgs: argsSummary,
                        createdAtMs: tsMs,
                      },
                    ],
                  };
                });
              }
              break;
            case "run.tool.result":
              if (skey) {
                const tsMs = Math.floor(ev.ts_ns / 1_000_000);
                const toolName = String(ev.payload.tool_name ?? "");
                const toolStatus = String(ev.payload.status ?? "");
                const summary = String(ev.payload.summary ?? "");
                updateSession(skey, (p) => ({
                  ...p,
                  turns: [
                    ...p.turns,
                    {
                      id: `tool_res_${ev.seq}`,
                      role: "tool",
                      text: `${toolName} -> ${toolStatus}: ${summary}`,
                      toolName,
                      toolStatus,
                      createdAtMs: tsMs,
                    },
                  ],
                }));
              }
              break;
            case "run.steps.updated":
              if (skey) {
                const rawSteps = Array.isArray(ev.payload.steps) ? ev.payload.steps : [];
                const parsed: StepItem[] = rawSteps.map((s) => {
                  const m = s as Record<string, unknown>;
                  return {
                    title: String(m.title ?? ""),
                    status: String(m.status ?? "pending") as StepItem["status"],
                  };
                });
                updateSession(skey, (p) => ({ ...p, steps: parsed }));
              }
              break;
            case "run.steered":
              if (skey) {
                const sr: SteerRecord = {
                  steer_id: String(ev.payload.steer_id ?? `str_${ev.seq}`),
                  message: String(ev.payload.message ?? ""),
                  mode: String(ev.payload.mode ?? "inject") === "interrupt" ? "interrupt" : "inject",
                  applied: false,
                  created_at_ns: Number(ev.payload.created_at_ns ?? ev.ts_ns),
                };
                updateSession(skey, (p) => ({
                  ...p,
                  steers: [...p.steers.filter((s) => s.steer_id !== sr.steer_id), sr],
                }));
                emitStatus(`Steer [${sr.mode}] queued`);
              }
              break;
            case "run.steer.applied":
              if (skey) {
                const sid = String(ev.payload.steer_id ?? "");
                updateSession(skey, (p) => ({
                  ...p,
                  steers: p.steers.map((s) => (s.steer_id === sid ? { ...s, applied: true } : s)),
                }));
              }
              break;
            case "run.approval.required":
              if (skey) {
                const ap = approvalFromPayload(ev);
                setApprovals((prev) => [...prev.filter((a) => a.approval_id !== ap.approval_id), ap]);
                updateSession(skey, (p) => ({
                  ...p,
                  pendingApproval: ap,
                  activeStatus: "waiting_approval",
                }));
              }
              refreshSessions = true;
              break;
            case "run.approval.resolved":
              if (skey) {
                const resolvedId = String(ev.payload.approval_id ?? "");
                setApprovals((prev) => prev.filter((a) => a.approval_id !== resolvedId));
                updateSession(skey, (p) => ({
                  ...p,
                  pendingApproval: null,
                  activeStatus: "running",
                }));
              }
              refreshApprovals = true;
              refreshSessions = true;
              break;
            case "run.completed":
              if (skey) {
                const tsMs = Math.floor(ev.ts_ns / 1_000_000);
                const payloadResp = String(ev.payload.response_text ?? "");
                const payloadThink = String(ev.payload.thinking_text ?? "");
                updateSession(skey, (p) => {
                  const hasActive = Boolean(p.activeText || p.activeThinking);
                  const nextTurns: TurnItem[] = hasActive
                    ? [
                        ...p.turns,
                        {
                          id: `asst_${ev.seq}`,
                          role: "assistant",
                          text: p.activeText || payloadResp,
                          thinking: p.activeThinking || undefined,
                          createdAtMs: tsMs,
                        },
                      ]
                    : payloadResp || payloadThink
                      ? [
                          ...p.turns,
                          {
                            id: `asst_${ev.seq}`,
                            role: "assistant",
                            text: payloadResp,
                            thinking: payloadThink || undefined,
                            createdAtMs: tsMs,
                          },
                        ]
                      : p.turns;
                  return {
                    ...p,
                    turns: nextTurns,
                    activeThinking: "",
                    activeText: "",
                    activeStatus: "idle",
                    activeRunId: null,
                    activeStartedAtMs: undefined,
                  };
                });
              }
              refreshSessions = true;
              break;
            case "run.cancelled":
              if (ev.run_id) markRunCancelled(ev.run_id);
              if (skey) {
                finalizeLocalCancelled(skey, ev.run_id);
              }
              refreshSessions = true;
              emitStatus("Run cancelled");
              break;
            case "run.failed":
              if (skey) {
                updateSession(skey, (p) => ({
                  ...p,
                  activeStatus: "failed",
                  activeRunId: null,
                  activeStartedAtMs: undefined,
                }));
              }
              refreshSessions = true;
              emitStatus(`Run failed: ${String(ev.payload.error ?? "unknown")}`, "error", "news");
              break;
            case "run.compacted":
              if (skey) {
                updateSession(skey, (p) => ({ ...p, compactedCount: p.compactedCount + 1 }));
              }
              emitStatus(`Context compacted (${String(ev.payload.events_summarized ?? "?")} events)`, "info", "news");
              break;
            case "budget.warning":
              refreshBudgets = true;
              emitStatus(`Budget warning: ${String(ev.payload.reason ?? "")}`, "info", "news");
              break;
            case "budget.exceeded":
              refreshBudgets = true;
              emitStatus(`Budget exceeded: ${String(ev.payload.reason ?? "")}`, "error", "news");
              break;
            case "eval.progress":
              emitStatus(
                `Eval ${String(ev.payload.model ?? "")} ${String(ev.payload.cassette ?? "")}: ${ev.payload.passed ? "PASS" : "FAIL"}`,
                "info",
                "news",
              );
              break;
            case "eval.completed":
              refreshEvals = true;
              emitStatus(`Eval completed: ${String(ev.payload.eval_run_id ?? "")}`, "info", "news");
              break;
            case "config.updated":
              getConfig(socketPath).then(setDaemonConfig).catch(() => {});
              break;
            case "mcp.server.warning":
              emitStatus(
                `MCP warning (${String(ev.payload.server ?? "?")}): ${String(ev.payload.error ?? "failed")}`,
                "error",
                "news",
              );
              break;
          }
        }

        if (refreshTraces) {
          listTraces(socketPath).then(setTraces).catch(() => {});
          refreshBudgets = true;
        }
        if (refreshSessions) {
          refreshSessionsList(true);
        }
        if (refreshApprovals) {
          listApprovals(socketPath)
            .then((list) => {
              setApprovals(list);
              const cur = routeRef.current;
              if (cur.page === "agent" && cur.sessionId) {
                const match = list.find((a) => a.session_id === cur.sessionId) ?? null;
                updateSession(cur.sessionId, (p) => ({ ...p, pendingApproval: match }));
              }
            })
            .catch(() => {});
        }
        if (refreshBudgets && routeRef.current.page === "agent" && routeRef.current.sessionId) {
          const sid = routeRef.current.sessionId;
          getBudgets(socketPath, sid)
            .then((b) => updateSession(sid, (p) => ({ ...p, budgetSummary: formatBudget(b) })))
            .catch(() => {});
        }
        if (refreshEvals) {
          listEvals(socketPath).then(setEvalRuns).catch(() => {});
        }
      },
    });
    const unsubscribe = subscribeEvents(socketPath, 0, (ev) => coalescer.push(ev), SUBSCRIBED_TOPICS);
    return () => {
      unsubscribe();
      coalescer.dispose();
    };
  }, [socketPath, updateSession, refreshSessionsList, emitStatus]);

  const handleRouteChange = useCallback(
    (next: Route) => {
      setRoute(next);
      if (persistUI) {
        try {
          saveUIState({
            version: 2,
            theme,
            iconStyle,
            graphicsMode,
            transcriptMode: transcriptModeRef.current,
            sampling: samplingRef.current,
            lastRoute: next.page,
            lastSessionId: next.page === "agent" ? next.sessionId : undefined,
          });
        } catch {
          // Ignore non-fatal UI state write error.
        }
      }
    },
    [persistUI, theme, iconStyle, graphicsMode],
  );

  const handleSavePreferences = useCallback(
    (
      nextTheme: ThemeId,
      nextIcons: IconStyle,
      nextGraphics: GraphicsMode,
      nextSampling?: ModelSamplingPrefs,
      nextTranscriptMode?: TranscriptViewMode,
    ) => {
      const effectiveSampling = nextSampling ?? samplingRef.current;
      const effectiveTranscript = nextTranscriptMode ?? transcriptModeRef.current;
      setTheme(nextTheme);
      setIconStyle(nextIcons);
      setGraphicsMode(nextGraphics);
      setTranscriptMode(effectiveTranscript);
      transcriptModeRef.current = effectiveTranscript;
      setSampling(effectiveSampling);
      samplingRef.current = effectiveSampling;
      if (persistUI) {
        try {
          saveUIState({
            version: 2,
            theme: nextTheme,
            iconStyle: nextIcons,
            graphicsMode: nextGraphics,
            transcriptMode: effectiveTranscript,
            sampling: effectiveSampling,
            lastRoute: routeRef.current.page,
            lastSessionId: routeRef.current.page === "agent" ? routeRef.current.sessionId : undefined,
          });
        } catch (err) {
          emitStatus(`Couldn't save preferences: ${String(err)}`, "error", "news");
        }
      }
    },
    [persistUI, emitStatus],
  );

  const handleChangeTranscriptMode = useCallback(
    (nextMode: TranscriptViewMode) => {
      setTranscriptMode(nextMode);
      transcriptModeRef.current = nextMode;
      if (persistUI) {
        try {
          saveUIState({
            version: 2,
            theme,
            iconStyle,
            graphicsMode,
            transcriptMode: nextMode,
            sampling: samplingRef.current,
            lastRoute: routeRef.current.page,
            lastSessionId: routeRef.current.page === "agent" ? routeRef.current.sessionId : undefined,
          });
        } catch (err) {
          emitStatus(`Couldn't save view mode: ${String(err)}`, "error", "news");
        }
      }
    },
    [persistUI, theme, iconStyle, graphicsMode, emitStatus],
  );

  const handleUpdateSampling = useCallback(
    (nextSampling: ModelSamplingPrefs) => {
      setSampling(nextSampling);
      samplingRef.current = nextSampling;
      if (persistUI) {
        try {
          saveUIState({
            version: 2,
            theme,
            iconStyle,
            graphicsMode,
            transcriptMode: transcriptModeRef.current,
            sampling: nextSampling,
            lastRoute: routeRef.current.page,
            lastSessionId: routeRef.current.page === "agent" ? routeRef.current.sessionId : undefined,
          });
        } catch (err) {
          emitStatus(`Couldn't save model settings: ${String(err)}`, "error", "news");
        }
      }
    },
    [persistUI, theme, iconStyle, graphicsMode, emitStatus],
  );

  const handleRefreshConfig = useCallback(() => {
    getConfig(socketPath)
      .then(setDaemonConfig)
      .catch((err) => emitStatus(`Couldn't load config: ${String(err)}`, "error", "news"));
  }, [socketPath, emitStatus]);

  const handleSaveDaemonConfig = useCallback(
    (patch: UpdateConfigRequest) => {
      updateConfig(socketPath, patch)
        .then((next) => {
          setDaemonConfig(next);
          emitStatus("Daemon config saved & reloaded");
        })
        .catch((err) => emitStatus(`Config save failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, emitStatus],
  );

  const handleUpsertMCPServer = useCallback(
    (spec: MCPServerSpec) => {
      upsertMCPServer(socketPath, spec)
        .then(() => getConfig(socketPath))
        .then((next) => {
          setDaemonConfig(next);
          emitStatus(`Saved MCP server "${spec.name}"`);
        })
        .catch((err) => emitStatus(`MCP save failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, emitStatus],
  );

  const handleDeleteMCPServer = useCallback(
    (name: string) => {
      deleteMCPServer(socketPath, name)
        .then(() => getConfig(socketPath))
        .then((next) => {
          setDaemonConfig(next);
          setMcpProbes((prev) => {
            const copy = { ...prev };
            delete copy[name];
            return copy;
          });
          emitStatus(`Removed MCP server "${name}"`);
        })
        .catch((err) => emitStatus(`MCP delete failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, emitStatus],
  );

  const handleTestMCPServer = useCallback(
    (name: string) => {
      testMCPServer(socketPath, name)
        .then((probe) => {
          setMcpProbes((prev) => ({ ...prev, [name]: probe }));
          if (probe.connected) {
            emitStatus(`MCP "${name}": connected (${probe.tool_count} tools, ${probe.latency_ms}ms)`);
          } else {
            emitStatus(`MCP "${name}": ${probe.error || "unreachable"}`, "error", "news");
          }
        })
        .catch((err) => emitStatus(`MCP test failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, emitStatus],
  );

  const handleDiscoverJetBrains = useCallback(() => {
    setJetbrainsDiscovering(true);
    discoverJetBrains(socketPath)
      .then((list) => {
        setJetbrainsCandidates(list);
        emitStatus(
          list.length > 0
            ? `Found ${list.length} JetBrains IDE(s)`
            : "No running JetBrains IDEs detected on local MCP ports",
        );
      })
      .catch((err) => emitStatus(`JetBrains scan failed: ${String(err)}`, "error", "news"))
      .finally(() => setJetbrainsDiscovering(false));
  }, [socketPath, emitStatus]);

  const handleConnectJetBrains = useCallback(
    (candidate?: JetBrainsCandidate) => {
      connectJetBrains(socketPath, {
        ide: candidate?.ide || "intellij",
        url: candidate?.url,
        name: candidate?.name,
        tool_policy: "ask_user",
      })
        .then((res) => {
          setMcpProbes((prev) => ({ ...prev, [res.server.name]: res.probe }));
          return Promise.all([getConfig(socketPath), discoverJetBrains(socketPath)]).then(([cfg, list]) => {
            setDaemonConfig(cfg);
            setJetbrainsCandidates(list);
            if (res.probe.connected) {
              emitStatus(`Connected ${res.server.name} (${res.probe.tool_count} tools)`);
            } else {
              emitStatus(`Saved ${res.server.name}, probe failed: ${res.probe.error || "offline"}`, "error", "news");
            }
          });
        })
        .catch((err) => emitStatus(`JetBrains connect failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, emitStatus],
  );

  const handleUpdateWorkspace = useCallback(
    (sessionId: string | undefined, nextPath: string) => {
      if (!sessionId) {
        const res = validateLocalDir(nextPath, defaultWorkspaceRef.current);
        if (res.error || !res.path) {
          emitStatus(res.error ?? "Invalid workspace directory", "error", "news");
          return;
        }
        setDefaultWorkspace(res.path);
        updateSession(DRAFT_KEY, (p) => ({ ...p, workspaceRoot: res.path }));
        emitStatus(`Default workspace set to ${res.path}`);
        return;
      }
      updateSessionApi(socketPath, sessionId, { workspace_root: nextPath })
        .then((updated) => {
          setSessions((prev) =>
            prev.map((s) =>
              s.session_id === updated.session_id
                ? { ...s, workspace_root: updated.workspace_root, context_dirs: updated.context_dirs }
                : s,
            ),
          );
          updateSession(updated.session_id, (p) => ({
            ...p,
            workspaceRoot: updated.workspace_root,
            contextDirs: updated.context_dirs ?? p.contextDirs,
          }));
          emitStatus(`Workspace updated to ${updated.workspace_root}`);
        })
        .catch((err) => emitStatus(`Workspace update failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, updateSession, emitStatus],
  );

  const handleUpdateContextDirs = useCallback(
    (sessionId: string | undefined, nextDirs: ContextDir[]) => {
      if (!sessionId) {
        const validated: ContextDir[] = [];
        for (const d of nextDirs) {
          const res = validateLocalDir(d.path, defaultWorkspaceRef.current);
          if (res.error || !res.path) {
            emitStatus(res.error ?? "Invalid context directory", "error", "news");
            return;
          }
          validated.push({ path: res.path, mode: d.mode === "ro" ? "ro" : "rw" });
        }
        const deduped = dedupDirs(validated);
        setDefaultContextDirs(deduped);
        updateSession(DRAFT_KEY, (p) => ({ ...p, contextDirs: deduped }));
        emitStatus(`Default context dirs: ${deduped.length}`);
        return;
      }
      updateSessionApi(socketPath, sessionId, { context_dirs: nextDirs })
        .then((updated) => {
          setSessions((prev) =>
            prev.map((s) =>
              s.session_id === updated.session_id
                ? { ...s, workspace_root: updated.workspace_root, context_dirs: updated.context_dirs }
                : s,
            ),
          );
          updateSession(updated.session_id, (p) => ({
            ...p,
            workspaceRoot: updated.workspace_root,
            contextDirs: updated.context_dirs ?? [],
          }));
          emitStatus(`Context dirs updated (${updated.context_dirs?.length ?? 0})`);
        })
        .catch((err) => emitStatus(`Context dirs update failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, updateSession, emitStatus],
  );

  const handleUpdateGlobalDirs = useCallback(
    (nextDirs: ContextDir[]) => {
      const baseSandbox = daemonConfig?.sandbox ?? {
        mode: "strict" as const,
        bwrap_path: "/usr/bin/bwrap",
        allow_network: false,
      };
      updateConfig(socketPath, {
        sandbox: {
          ...baseSandbox,
          extra_dirs: nextDirs,
        },
      })
        .then((next) => {
          setDaemonConfig(next);
          emitStatus(`Global sandbox dirs updated (${next.sandbox.extra_dirs?.length ?? 0})`);
        })
        .catch((err) => emitStatus(`Global dirs update failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, daemonConfig, emitStatus],
  );

  const handleCompactSession = useCallback(
    (sessionId: string | undefined, instructions: string) => {
      if (!sessionId) {
        emitStatus("Start a conversation before compacting", "info", "reply");
        return;
      }
      const curState = sessionStatesRef.current[sessionId];
      const chosenModel = (curState?.modelOverride ?? activeModel) || undefined;
      compactSession(socketPath, sessionId, {
        model: chosenModel,
        instructions: instructions || undefined,
      })
        .then((res) => {
          hydrateSession(sessionId);
          refreshSessionsList(true);
          if (res.events_summarized === 0) {
            emitStatus(
              `Nothing to compact (${formatCompactTokens(res.tokens_before)} / ${formatCompactTokens(res.context_window)} ctx)`,
              "info",
              "news",
            );
          } else {
            emitStatus(
              `Compacted ${res.events_summarized} events (${formatCompactTokens(res.tokens_before)} -> ${formatCompactTokens(res.tokens_after)} / ${formatCompactTokens(res.context_window)} ctx)`,
              "info",
              "news",
            );
          }
        })
        .catch((err) => emitStatus(`Compact failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, activeModel, hydrateSession, refreshSessionsList, emitStatus],
  );

  const handleExportSession = useCallback(
    (sessionId: string | undefined, outputPath: string) => {
      if (!sessionId) {
        emitStatus("Start or open a session before exporting", "info", "reply");
        return;
      }
      const activeSes = sessions.find((s) => s.session_id === sessionId);
      const baseDir = activeSes?.workspace_root || defaultWorkspace || process.cwd();
      const defaultFile = `${sessionId}-export.json`;
      exportSession(socketPath, sessionId)
        .then((exported) => {
          let raw = outputPath.trim();
          if (raw === "~") raw = os.homedir();
          else if (raw.startsWith("~/")) raw = path.join(os.homedir(), raw.slice(2));
          let dest = raw ? (path.isAbsolute(raw) ? raw : path.resolve(baseDir, raw)) : path.join(baseDir, defaultFile);
          if (fs.existsSync(dest) && fs.statSync(dest).isDirectory()) {
            dest = path.join(dest, defaultFile);
          }
          fs.mkdirSync(path.dirname(dest), { recursive: true });
          fs.writeFileSync(dest, JSON.stringify(exported, null, 2) + "\n", { mode: 0o600 });
          emitStatus(
            `Exported session (${exported.turns.length} turns, ${exported.events.length} events) -> ${dest}`,
            "info",
            "news",
          );
        })
        .catch((err) => emitStatus(`Export failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, sessions, defaultWorkspace, emitStatus],
  );

  const handleRefreshModels = useCallback(() => {
    listProxyModels(initialHealth.proxy_listen)
      .then((list) => {
        setModels(list);
        if (list.length > 0) emitStatus(`Refreshed ${list.length} models`);
      })
      .catch(() => {});
  }, [initialHealth.proxy_listen, emitStatus]);

  const handleSelectModel = useCallback(
    (modelId: string, sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      setActiveModel(modelId);
      updateSession(key, (p) => ({ ...p, modelOverride: modelId }));
      emitStatus(`Model set to ${modelId || "default"}`);
    },
    [updateSession, emitStatus],
  );

  const handleCyclePolicyProfile = useCallback(
    (sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      updateSession(key, (p) => {
        const next = PROFILE_ORDER[(PROFILE_ORDER.indexOf(p.policyProfile) + 1) % PROFILE_ORDER.length]!;
        emitStatus(`Autonomy mode: ${next}`);
        return { ...p, policyProfile: next };
      });
    },
    [updateSession, emitStatus],
  );

  const handleNewSession = useCallback(() => {
    updateSession(DRAFT_KEY, (p) => ({ ...emptySessionState(p.policyProfile), modelOverride: p.modelOverride }));
  }, [updateSession]);

  const handleClearTurns = useCallback(
    (sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      updateSession(key, (p) => ({ ...p, turns: [], activeThinking: "", activeText: "" }));
      emitStatus("Transcript cleared");
    },
    [updateSession, emitStatus],
  );

  const handleCancelRun = useCallback(
    (sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      const draftSid = !sessionId ? sessionStatesRef.current[DRAFT_KEY]?.sessionId : undefined;
      const rid =
        sessionStatesRef.current[key]?.activeRunId ??
        (sessionId ? sessionsRef.current.find((s) => s.session_id === sessionId)?.active_run_id : undefined) ??
        (draftSid ? sessionStatesRef.current[draftSid]?.activeRunId : undefined);
      const targetKey = !sessionId && draftSid ? draftSid : key;

      if (rid) {
        finalizeLocalCancelled(targetKey, rid);
        cancelRun(socketPath, rid)
          .then(() => {
            refreshSessionsList(true);
            emitStatus(`Stopped run ${rid.slice(0, 10)}`);
          })
          .catch((err) => emitStatus(`Stop failed: ${String(err)}`, "error", "reply"));
        return;
      }

      pendingCancelKeysRef.current.add(key);
      finalizeLocalCancelled(key, null);
      if (sessionId) {
        getSessionQueue(socketPath, sessionId)
          .then((q) => {
            if (q.active_run_id) {
              pendingCancelKeysRef.current.delete(key);
              markRunCancelled(q.active_run_id);
              return cancelRun(socketPath, q.active_run_id).then(() => {
                refreshSessionsList(true);
                emitStatus(`Stopped run ${q.active_run_id!.slice(0, 10)}`);
              });
            }
            return undefined;
          })
          .catch(() => {});
      }
    },
    [socketPath, finalizeLocalCancelled, markRunCancelled, refreshSessionsList, emitStatus],
  );

  const handleStopSession = useCallback(
    (ses: Session) => {
      const runId = ses.active_run_id ?? sessionStatesRef.current[ses.session_id]?.activeRunId;
      const tasks: Promise<unknown>[] = [];
      if (runId) tasks.push(cancelRun(socketPath, runId));
      if ((ses.queued_count ?? 0) > 0) tasks.push(clearSessionQueue(socketPath, ses.session_id));
      Promise.all(tasks)
        .then(() => refreshSessionsList(true))
        .catch((err) => emitStatus(`Stop failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, refreshSessionsList, emitStatus],
  );

  const handleForkSession = useCallback(
    (sessionId: string) => {
      forkSession(socketPath, sessionId)
        .then((forked) => {
          refreshSessionsList(true);
          hydrateSession(forked.session_id);
          pushRoute({ page: "agent", sessionId: forked.session_id });
          emitStatus(`Forked ${forked.session_id}`);
        })
        .catch((err) => emitStatus(`Fork failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, refreshSessionsList, hydrateSession, emitStatus],
  );

  const handleRenameSession = useCallback(
    (sessionId: string | undefined, title: string, autoGenerate: boolean) => {
      if (!sessionId) {
        const nextTitle = title.trim();
        if (!nextTitle) {
          emitStatus("Enter a name before starting the session", "info", "reply");
          return;
        }
        updateSession(DRAFT_KEY, (p) => ({ ...p, title: nextTitle }));
        emitStatus(`Draft named "${nextTitle}"`);
        return;
      }
      updateSessionApi(socketPath, sessionId, {
        title: title.trim() || undefined,
        auto_generate: autoGenerate,
      })
        .then((updated) => {
          setSessions((prev) =>
            prev.map((s) => (s.session_id === updated.session_id ? { ...s, title: updated.title } : s)),
          );
          updateSession(updated.session_id, (p) => ({ ...p, title: updated.title }));
          refreshSessionsList(true);
          emitStatus(`Renamed to "${updated.title}"`);
        })
        .catch((err) => emitStatus(`Rename failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, updateSession, refreshSessionsList, emitStatus],
  );

  const handleDeleteSession = useCallback(
    (ses: Session) => {
      const label = ses.title || ses.session_id;
      deleteSession(socketPath, ses.session_id)
        .then(() => {
          setSessions((prev) => prev.filter((s) => s.session_id !== ses.session_id));
          setApprovals((prev) => prev.filter((a) => a.session_id !== ses.session_id));
          setSessionStates((prev) => {
            if (!(ses.session_id in prev)) return prev;
            const next = { ...prev };
            delete next[ses.session_id];
            sessionStatesRef.current = next;
            return next;
          });
          if (routeRef.current.page === "agent" && routeRef.current.sessionId === ses.session_id) {
            pushRoute({ page: "home" });
          }
          refreshSessionsList(true);
          emitStatus(`Deleted ${label}`);
        })
        .catch((err) => emitStatus(`Delete failed: ${String(err)}`, "error", "news"));
    },
    [socketPath, refreshSessionsList, emitStatus],
  );

  const handleSteerRun = useCallback(
    (message: string, mode: "inject" | "interrupt", sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      const rid = sessionStatesRef.current[key]?.activeRunId;
      if (!rid) {
        emitStatus("No active run to steer", "info", "reply");
        return;
      }
      steerRun(socketPath, rid, message, mode)
        .then((res) => emitStatus(`Steer [${res.mode}] accepted (${res.pending_count} pending)`))
        .catch((err) => emitStatus(`Steer failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, emitStatus],
  );

  const handlePopQueued = useCallback(
    (sessionId?: string): string | void => {
      const key = sessionId ?? DRAFT_KEY;
      const q = sessionStatesRef.current[key]?.queuedRuns ?? [];
      const last = q[q.length - 1];
      if (!last) return;
      cancelRun(socketPath, last.run_id)
        .then(() => {
          const seq = injectSeqRef.current++;
          updateSession(key, (p) => ({
            ...p,
            queuedRuns: p.queuedRuns.filter((r) => r.run_id !== last.run_id),
            injectedDraft: { seq, text: last.prompt },
          }));
          emitStatus("Popped queued prompt to composer");
        })
        .catch((err) => emitStatus(`Pop failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, updateSession, emitStatus],
  );

  const handleClearQueue = useCallback(
    (sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      const sesId = sessionStatesRef.current[key]?.sessionId ?? sessionId;
      if (!sesId) return;
      clearSessionQueue(socketPath, sesId)
        .then((res) => {
          updateSession(key, (p) => ({ ...p, queuedRuns: [] }));
          refreshSessionsList(true);
          emitStatus(`Cleared ${res.cleared_count} queued run(s)`);
        })
        .catch((err) => emitStatus(`Clear queue failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, updateSession, refreshSessionsList, emitStatus],
  );

  const handleSubmitPrompt = useCallback(
    (prompt: string, sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      const trimmed = prompt.trim();
      const curState = sessionStatesRef.current[key] ?? emptySessionState();
      if (trimmed === "/model") {
        emitStatus(`Current model: ${(curState.modelOverride ?? activeModel) || "default"}`);
        return;
      }
      if (trimmed.startsWith("/model ")) {
        const next = trimmed.slice("/model ".length).trim();
        handleSelectModel(!next || next === "default" ? "" : next, sessionId);
        return;
      }
      const chosenModel = (curState.modelOverride ?? activeModel) || undefined;
      pendingCancelKeysRef.current.delete(key);
      if (curState.activeStatus !== "running") {
        updateSession(key, (p) => ({ ...p, activeStatus: "running", activeStartedAtMs: Date.now() }));
      }
      const draftWorkspace = curState.workspaceRoot ?? defaultWorkspaceRef.current;
      const draftDirs = curState.contextDirs ?? defaultContextDirsRef.current;
      startRun(socketPath, {
        prompt,
        ...(sessionId
          ? {}
          : {
              workspace_root: draftWorkspace,
              ...(draftDirs.length > 0 ? { context_dirs: draftDirs } : {}),
            }),
        session_id: sessionId,
        title: !sessionId && curState.title ? curState.title : undefined,
        model: chosenModel,
        policy_profile: curState.policyProfile,
        generation: samplingToGenerationSettings(samplingRef.current),
      })
        .then((res) => {
          runToSessionRef.current.set(res.run_id, res.session_id);
          if (pendingCancelKeysRef.current.has(key)) {
            pendingCancelKeysRef.current.delete(key);
            markRunCancelled(res.run_id);
            finalizeLocalCancelled(key, res.run_id);
            cancelRun(socketPath, res.run_id).catch(() => {});
            emitStatus(`Stopped run ${res.run_id.slice(0, 10)}`);
            return;
          }
          const draftSnapshot = !sessionId ? sessionStatesRef.current[DRAFT_KEY] : undefined;
          updateSession(res.session_id, (p) => ({
            ...p,
            sessionId: res.session_id,
            title: p.title ?? trimmed.slice(0, 64),
            turns: p.turns.length > 0 ? p.turns : (draftSnapshot?.turns ?? []),
            policyProfile: curState.policyProfile,
            modelOverride: curState.modelOverride,
            activeRunId: res.status === "queued" ? p.activeRunId : res.run_id,
            activeStatus: res.status === "queued" ? p.activeStatus : "running",
            activeStartedAtMs: res.status === "queued" ? p.activeStartedAtMs : Date.now(),
          }));
          if (!sessionId) {
            updateSession(DRAFT_KEY, (p) => ({
              ...emptySessionState(p.policyProfile),
              modelOverride: p.modelOverride,
              workspaceRoot: p.workspaceRoot,
              contextDirs: p.contextDirs,
            }));
            if (routeRef.current.page === "agent" && !routeRef.current.sessionId) {
              pushRoute({ page: "agent", sessionId: res.session_id });
            }
          }
          refreshSessionsList(true);
          emitStatus(
            res.status === "queued"
              ? `Queued run ${res.run_id.slice(0, 10)} (#${res.queue_position ?? "?"})`
              : `Started run ${res.run_id.slice(0, 10)}`,
          );
        })
        .catch((err) => {
          updateSession(key, (p) => ({ ...p, activeStatus: "failed" }));
          emitStatus(`Run failed: ${String(err)}`, "error", "reply");
        });
    },
    [socketPath, workspaceRoot, activeModel, handleSelectModel, updateSession, refreshSessionsList, emitStatus],
  );

  const handleDecideApproval = useCallback(
    (approvalId: string, decision: "approve_once" | "approve_session" | "deny", sessionId?: string) => {
      const key = sessionId ?? DRAFT_KEY;
      decideApproval(socketPath, approvalId, decision)
        .then((res) => {
          setApprovals((prev) => prev.filter((a) => a.approval_id !== approvalId));
          updateSession(key, (p) => ({ ...p, pendingApproval: null }));
          refreshSessionsList(true);
          emitStatus(`Approval ${res.approval_id.slice(0, 10)}: ${res.status}`);
          return listApprovals(socketPath).then((list) => {
            setApprovals(list);
            const next = list.find((a) => a.session_id === sessionId) ?? null;
            if (next) updateSession(key, (p) => ({ ...p, pendingApproval: next, activeStatus: "waiting_approval" }));
          });
        })
        .catch((err) => emitStatus(`Approval failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, updateSession, refreshSessionsList, emitStatus],
  );

  const handleSelectTrace = useCallback(
    (traceId: string) => {
      getTrace(socketPath, traceId).then(setDetail).catch(() => setDetail(null));
    },
    [socketPath],
  );

  const handleSaveCassette = useCallback(
    (traceId: string) => {
      saveCassette(socketPath, traceId)
        .then((sum) => {
          emitStatus(`Saved cassette ${sum.cassette_sha256.slice(0, 12)} (${sum.redaction_count} redacted)`);
          return listTraces(socketPath).then(setTraces);
        })
        .catch((err) => emitStatus(`Save failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, emitStatus],
  );

  const handleReplayTrace = useCallback(
    (trace: ProxyTrace) => {
      const run = async () => {
        let sha = trace.cassette_sha256;
        if (!sha) {
          const sum = await saveCassette(socketPath, trace.trace_id);
          sha = sum.cassette_sha256;
        }
        const res = await replayCassette(socketPath, sha, "replay");
        emitStatus(
          `Replayed ${sha.slice(0, 12)} in ${res.duration_ms.toFixed(1)}ms (repairs: ${res.repairs.join(",") || "none"})`,
        );
      };
      run().catch((err) => emitStatus(`Replay failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, emitStatus],
  );

  const handleRunEval = useCallback(
    (suiteName: string, mode: "replay" | "live") => {
      runEval(socketPath, { suite_name: suiteName, mode })
        .then((rep) => {
          setActiveEvalDetail(rep);
          emitStatus(`Eval ${rep.eval_run_id.slice(0, 10)} completed (${rep.results.length} cases)`);
          return listEvals(socketPath).then(setEvalRuns);
        })
        .catch((err) => emitStatus(`Eval failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, emitStatus],
  );

  const handleExportEval = useCallback(
    (evalRunId: string) => {
      getEval(socketPath, evalRunId)
        .then((rep) => {
          setActiveEvalDetail(rep);
          emitStatus(`Loaded eval report ${rep.eval_run_id} (${rep.results.length} results)`);
        })
        .catch((err) => emitStatus(`Export failed: ${String(err)}`, "error", "reply"));
    },
    [socketPath, emitStatus],
  );

  return (
    <App
      health={initialHealth}
      sessions={sessions}
      pendingApprovals={approvals}
      activeModel={activeModel}
      models={models}
      workspaceRoot={defaultWorkspace}
      defaultContextDirs={defaultContextDirs}
      traces={traces}
      selectedTraceDetail={detail}
      evalRuns={evalRuns}
      activeEvalDetail={activeEvalDetail}
      statusMessage={status.text}
      statusMessageSeverity={status.severity}
      statusMessageKind={status.kind}
      statusMessageSeq={status.seq}
      socketPath={socketPath}
      initialRoute={initialRoute}
      forcedRoute={forcedRoute}
      initialTheme={theme}
      initialIconStyle={iconStyle}
      initialGraphicsMode={graphicsMode}
      initialTranscriptMode={transcriptMode}
      initialSampling={sampling}
      daemonConfig={daemonConfig}
      mcpProbes={mcpProbes}
      jetbrainsCandidates={jetbrainsCandidates}
      jetbrainsDiscovering={jetbrainsDiscovering}
      graphicsSupported={graphicsSupported}
      graphicsReason={graphicsReason}
      mouseEnabled={mouseEnabled}
      sessionStates={sessionStates}
      homeReloading={homeReloading}
      homeLoadError={homeLoadError}
      onRouteChange={handleRouteChange}
      onOpenSession={hydrateSession}
      onForkSession={handleForkSession}
      onStopSession={handleStopSession}
      onRenameSession={handleRenameSession}
      onDeleteSession={handleDeleteSession}
      onRefreshSessions={() => refreshSessionsList(false)}
      onSavePreferences={handleSavePreferences}
      onChangeTranscriptMode={handleChangeTranscriptMode}
      onCompactSession={handleCompactSession}
      onExportSession={handleExportSession}
      onUpdateSampling={handleUpdateSampling}
      onRefreshConfig={handleRefreshConfig}
      onSaveDaemonConfig={handleSaveDaemonConfig}
      onUpsertMCPServer={handleUpsertMCPServer}
      onDeleteMCPServer={handleDeleteMCPServer}
      onTestMCPServer={handleTestMCPServer}
      onDiscoverJetBrains={handleDiscoverJetBrains}
      onConnectJetBrains={handleConnectJetBrains}
      onUpdateWorkspace={handleUpdateWorkspace}
      onUpdateContextDirs={handleUpdateContextDirs}
      onUpdateGlobalDirs={handleUpdateGlobalDirs}
      onSubmitPrompt={handleSubmitPrompt}
      onSteerRun={handleSteerRun}
      onPopQueued={handlePopQueued}
      onClearQueue={handleClearQueue}
      onCyclePolicyProfile={handleCyclePolicyProfile}
      onCancelRun={handleCancelRun}
      onSelectModel={handleSelectModel}
      onRefreshModels={handleRefreshModels}
      onNewSession={handleNewSession}
      onClearTurns={handleClearTurns}
      onDecideApproval={handleDecideApproval}
      onSelectTrace={handleSelectTrace}
      onSaveCassette={handleSaveCassette}
      onReplayTrace={handleReplayTrace}
      onRunEval={handleRunEval}
      onExportEval={handleExportEval}
    />
  );
}

async function main(): Promise<void> {
  const args = process.argv.slice(2);
  const socketPath = defaultSocketPath();
  const dbPath = defaultDBPath();
  const daemonBin = resolveDaemonBin();
  const bwd = process.env.BUILD_WORKING_DIRECTORY || process.cwd();
  const explicitWS =
    parseFlag(args, "--workspace") ??
    parseFlag(args, "--cwd") ??
    parseFlag(args, "-C") ??
    process.env.AID_WORKSPACE;
  let workspaceRoot = bwd;
  if (explicitWS) {
    const wsRes = validateLocalDir(explicitWS, bwd);
    if (wsRes.error || !wsRes.path) {
      throw new Error(`Invalid workspace directory ${explicitWS}: ${wsRes.error}`);
    }
    workspaceRoot = wsRes.path;
  }
  const initialContextDirs = dedupDirs(
    parseRepeatableFlag(args, "--add-dir").map((raw) => parseDirFlagValue(raw, workspaceRoot)),
  );
  const wsSuites = path.join(workspaceRoot, "evals", "suites");
  const bwdSuites = path.join(bwd, "evals", "suites");
  const suitesDir =
    process.env.AID_SUITES_DIR ||
    (fs.existsSync(wsSuites) ? wsSuites : fs.existsSync(bwdSuites) ? bwdSuites : undefined);

  const themeArg = parseFlag(args, "--theme");
  const sessionArg = parseFlag(args, "--session");
  const noRestore = args.includes("--no-restore");
  const inline = args.includes("--inline");
  const saved = !noRestore ? loadUIState() : null;

  const health = await ensureDaemon({ socketPath, dbPath, daemonBin, suitesDir });
  const [sessions, traces, approvals, evalRuns, models, initialConfig] = await Promise.all([
    listSessions(socketPath),
    listTraces(socketPath),
    listApprovals(socketPath),
    listEvals(socketPath),
    listProxyModels(health.proxy_listen),
    getConfig(socketPath).catch(() => null),
  ]);

  let initialRoute: Route = { page: "home" };
  if (args.includes("inspect")) {
    initialRoute = { page: "proxy" };
  } else if (args.includes("eval")) {
    initialRoute = { page: "eval" };
  } else if (args.includes("--new")) {
    initialRoute = { page: "agent" };
  } else if (sessionArg) {
    initialRoute = { page: "agent", sessionId: sessionArg };
  } else if (saved) {
    if (saved.lastRoute === "proxy") initialRoute = { page: "proxy" };
    else if (saved.lastRoute === "eval") initialRoute = { page: "eval" };
    else if (
      saved.lastRoute === "agent" &&
      saved.lastSessionId &&
      sessions.some((s) => s.session_id === saved.lastSessionId)
    ) {
      initialRoute = { page: "agent", sessionId: saved.lastSessionId };
    } else {
      initialRoute = { page: "home" };
    }
  }

  const initialTheme: ThemeId =
    themeArg === "ollie" || themeArg === "solar-forge"
      ? themeArg
      : saved?.theme ?? "solar-forge";
  const initialIconStyle: IconStyle = saved?.iconStyle ?? "plain";
  const savedGraphicsMode: GraphicsMode = saved?.graphicsMode ?? "auto";
  const gfxDetect = detectKittyGraphics({
    isTTY: Boolean(process.stdout.isTTY),
    env: process.env,
    args,
    mode: savedGraphicsMode,
  });
  const effectiveGraphicsMode: GraphicsMode = args.includes("--no-graphics")
    ? "off"
    : args.includes("--graphics")
      ? "on"
      : savedGraphicsMode;
  const viewArg = parseFlag(args, "--view")?.toLowerCase();
  const initialTranscriptMode: TranscriptViewMode = args.includes("--expanded")
    ? "expanded"
    : args.includes("--compact")
      ? "compact"
      : viewArg === "expanded" || viewArg === "compact"
        ? viewArg
        : saved?.transcriptMode ?? "compact";
  const mouseEnabled = !args.includes("--no-mouse");

  render(
    <LiveShell
      socketPath={socketPath}
      workspaceRoot={workspaceRoot}
      initialContextDirs={initialContextDirs}
      initialModel={parseFlag(args, "--model") ?? process.env.AID_MODEL ?? ""}
      initialModels={models}
      initialHealth={health}
      initialSessions={sessions}
      initialTraces={traces}
      initialApprovals={approvals}
      initialEvals={evalRuns}
      initialConfig={initialConfig}
      initialRoute={initialRoute}
      initialTheme={initialTheme}
      initialIconStyle={initialIconStyle}
      initialGraphicsMode={effectiveGraphicsMode}
      initialTranscriptMode={initialTranscriptMode}
      initialSampling={saved?.sampling ?? DEFAULT_SAMPLING_PREFS}
      graphicsSupported={gfxDetect.supported}
      graphicsReason={gfxDetect.reason}
      mouseEnabled={mouseEnabled}
      persistUI={!noRestore}
    />,
    {
      exitOnCtrlC: false,
      alternateScreen: !inline,
      incrementalRendering: true,
      kittyKeyboard: { mode: "auto", flags: ["disambiguateEscapeCodes"] },
    },
  );
}

main().catch((err) => {
  console.error("aid tui:", err instanceof Error ? err.message : String(err));
  process.exit(1);
});
