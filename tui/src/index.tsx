import fs from "node:fs";
import path from "node:path";
import { render } from "ink";
import React, { useCallback, useEffect, useRef, useState } from "react";
import { EventCoalescer } from "./client/coalescer.js";
import { loadWorkspaceLayout, saveWorkspaceLayout } from "./client/layout-store.js";
import {
  cancelRun,
  clearSessionQueue,
  decideApproval,
  defaultDBPath,
  defaultSocketPath,
  ensureDaemon,
  getBudgets,
  getEval,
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
  type ApprovalRequest,
  type BudgetSummary,
  type EvalRunDetail,
  type EvalRunSummary,
  type EventEnvelope,
  type HealthResponse,
  type ProxyModelInfo,
  type ProxyTrace,
  type ProxyTraceDetail,
  type Session,
  type SteerRecord,
  type StepItem,
} from "./client/uds-client.js";
import type { PolicyProfile, QueuedRunView, TurnItem } from "./views/AgentWorkspace.js";
import { App, type PaneAgentState, type ViewTab } from "./views/App.js";
import {
  createPresetLayout,
  getActiveTab,
  listLeaves,
  type LayoutPreset,
  type WorkspaceLayout,
} from "./views/layoutTree.js";
import type { ThemeId } from "./views/theme.js";

const SUBSCRIBED_TOPICS = [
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
  "budget.warning",
  "budget.exceeded",
  "eval.progress",
  "eval.completed",
];

const PROFILE_ORDER: PolicyProfile[] = ["default-strict", "auto-edit", "plan-readonly"];

function parseFlag(args: string[], flag: string): string | undefined {
  for (let i = 0; i < args.length; i++) {
    const arg = args[i] ?? "";
    if (arg === flag && args[i + 1]) return args[i + 1];
    if (arg.startsWith(`${flag}=`)) return arg.slice(flag.length + 1);
  }
  return undefined;
}

function initialTabFromArgs(args: string[]): ViewTab {
  if (args.includes("inspect")) return "proxy";
  if (args.includes("eval")) return "eval";
  return "agent";
}

function emptyPaneState(profile: PolicyProfile = "default-strict"): PaneAgentState {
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

interface LiveShellProps {
  socketPath: string;
  workspaceRoot: string;
  initialModel: string;
  initialModels: ProxyModelInfo[];
  initialHealth: HealthResponse;
  initialSessions: Session[];
  initialTraces: ProxyTrace[];
  initialApprovals: ApprovalRequest[];
  initialEvals: EvalRunSummary[];
  initialTab: ViewTab;
  initialLayout: WorkspaceLayout;
  initialTheme: ThemeId;
}

function LiveShell({
  socketPath,
  workspaceRoot,
  initialModel,
  initialModels,
  initialHealth,
  initialSessions,
  initialTraces,
  initialApprovals,
  initialEvals,
  initialTab,
  initialLayout,
  initialTheme,
}: LiveShellProps): React.ReactElement {
  const [sessions, setSessions] = useState<Session[]>(initialSessions);
  const [traces, setTraces] = useState<ProxyTrace[]>(initialTraces);
  const [evalRuns, setEvalRuns] = useState<EvalRunSummary[]>(initialEvals);
  const [activeEvalDetail, setActiveEvalDetail] = useState<EvalRunDetail | null>(null);
  const [detail, setDetail] = useState<ProxyTraceDetail | null>(null);
  const [models, setModels] = useState<ProxyModelInfo[]>(initialModels);
  const [statusMessage, setStatusMessage] = useState("");
  const [activeModel, setActiveModel] = useState(initialModel);
  const [layout, setLayout] = useState<WorkspaceLayout>(initialLayout);
  const [theme, setTheme] = useState<ThemeId>(initialTheme);

  const firstAgentPaneId = (() => {
    for (const t of initialLayout.tabs) {
      const leaf = listLeaves(t.root).find((l) => l.view === "agent");
      if (leaf) return leaf.id;
    }
    return "pane_1";
  })();

  const [paneStates, setPaneStates] = useState<Record<string, PaneAgentState>>(() => ({
    [firstAgentPaneId]: {
      ...emptyPaneState(),
      activeStatus: initialApprovals.length > 0 ? "waiting_approval" : "idle",
      pendingApproval: initialApprovals[0] ?? null,
    },
  }));

  const paneStatesRef = useRef(paneStates);
  paneStatesRef.current = paneStates;
  const sessionToPaneRef = useRef<Map<string, string>>(new Map());
  const runToPaneRef = useRef<Map<string, string>>(new Map());
  const layoutRef = useRef(layout);
  layoutRef.current = layout;
  const injectSeqRef = useRef(1);

  const activePaneId = (): string => getActiveTab(layoutRef.current).activePaneId;

  const updatePane = useCallback((paneId: string, updater: (prev: PaneAgentState) => PaneAgentState) => {
    setPaneStates((prev) => {
      const cur = prev[paneId] ?? emptyPaneState();
      return { ...prev, [paneId]: updater(cur) };
    });
  }, []);

  const resolvePaneForEvent = (ev: EventEnvelope): string => {
    if (ev.run_id && runToPaneRef.current.has(ev.run_id)) {
      return runToPaneRef.current.get(ev.run_id)!;
    }
    if (ev.session_id && sessionToPaneRef.current.has(ev.session_id)) {
      return sessionToPaneRef.current.get(ev.session_id)!;
    }
    return activePaneId();
  };

  const formatBudget = (b: BudgetSummary): string =>
    `cost: $${b.session_usd.toFixed(2)} (day $${b.daily_usd.toFixed(2)})${b.exceeded ? " [CAP]" : ""}`;

  useEffect(() => {
    const coalescer = new EventCoalescer<EventEnvelope>({
      intervalMs: 33,
      onBatch: (batch) => {
        let refreshTraces = false;
        let refreshSessions = false;
        let refreshApprovals = false;
        let refreshBudgets = false;
        let refreshEvals = false;
        let nextMsg: string | undefined;

        for (const ev of batch) {
          const pid = resolvePaneForEvent(ev);
          switch (ev.topic) {
            case "proxy.trace.done":
              refreshTraces = true;
              break;
            case "run.queued":
              if (ev.run_id && ev.session_id) {
                runToPaneRef.current.set(ev.run_id, pid);
                sessionToPaneRef.current.set(ev.session_id, pid);
              }
              nextMsg = `Queued follow-up (#${String(ev.payload.queue_position ?? "?")})`;
              break;
            case "run.queue.updated": {
              const rawQ = Array.isArray(ev.payload.queued) ? ev.payload.queued : [];
              const parsed: QueuedRunView[] = rawQ.map((item, idx) => {
                const m = item as Record<string, unknown>;
                return {
                  run_id: String(m.run_id ?? ""),
                  prompt: String(m.prompt ?? ""),
                  queue_position: Number(m.queue_position ?? idx + 1),
                };
              });
              updatePane(pid, (p) => ({ ...p, queuedRuns: parsed }));
              break;
            }
            case "run.started": {
              if (ev.run_id) runToPaneRef.current.set(ev.run_id, pid);
              if (ev.session_id) sessionToPaneRef.current.set(ev.session_id, pid);
              const prompt = ev.payload.prompt ? String(ev.payload.prompt) : "";
              updatePane(pid, (p) => ({
                ...p,
                activeStatus: "running",
                activeRunId: ev.run_id ?? p.activeRunId,
                activeThinking: "",
                activeText: "",
                steps: [],
                steers: [],
                turns: prompt ? [...p.turns, { id: `run_${ev.seq}`, role: "user", text: prompt }] : p.turns,
              }));
              break;
            }
            case "run.thinking": {
              const delta = String(ev.payload.delta ?? "");
              if (delta) updatePane(pid, (p) => ({ ...p, activeThinking: p.activeThinking + delta }));
              break;
            }
            case "run.token": {
              const delta = String(ev.payload.delta ?? "");
              if (delta) updatePane(pid, (p) => ({ ...p, activeText: p.activeText + delta }));
              break;
            }
            case "run.tool.called":
              updatePane(pid, (p) => ({
                ...p,
                turns: [
                  ...p.turns,
                  {
                    id: `tool_call_${ev.seq}`,
                    role: "tool",
                    text: `${String(ev.payload.tool_name ?? "")} [${String(ev.payload.capability_tier ?? "unknown")}] ${String(ev.payload.args_summary ?? "")}`,
                  },
                ],
              }));
              break;
            case "run.tool.result":
              updatePane(pid, (p) => ({
                ...p,
                turns: [
                  ...p.turns,
                  {
                    id: `tool_res_${ev.seq}`,
                    role: "tool",
                    text: `${String(ev.payload.tool_name ?? "")} -> ${String(ev.payload.status ?? "")}: ${String(ev.payload.summary ?? "")}`,
                  },
                ],
              }));
              break;
            case "run.steps.updated": {
              const rawSteps = Array.isArray(ev.payload.steps) ? ev.payload.steps : [];
              const parsed: StepItem[] = rawSteps.map((s) => {
                const m = s as Record<string, unknown>;
                return {
                  title: String(m.title ?? ""),
                  status: (String(m.status ?? "pending") as StepItem["status"]),
                };
              });
              updatePane(pid, (p) => ({ ...p, steps: parsed }));
              break;
            }
            case "run.steered": {
              const sr: SteerRecord = {
                steer_id: String(ev.payload.steer_id ?? `str_${ev.seq}`),
                message: String(ev.payload.message ?? ""),
                mode: String(ev.payload.mode ?? "inject") === "interrupt" ? "interrupt" : "inject",
                applied: false,
                created_at_ns: Number(ev.payload.created_at_ns ?? ev.ts_ns),
              };
              updatePane(pid, (p) => ({
                ...p,
                steers: [...p.steers.filter((s) => s.steer_id !== sr.steer_id), sr],
              }));
              nextMsg = `Steer [${sr.mode}] queued`;
              break;
            }
            case "run.steer.applied": {
              const sid = String(ev.payload.steer_id ?? "");
              updatePane(pid, (p) => ({
                ...p,
                steers: p.steers.map((s) => (s.steer_id === sid ? { ...s, applied: true } : s)),
              }));
              break;
            }
            case "run.approval.required":
              updatePane(pid, (p) => ({
                ...p,
                pendingApproval: approvalFromPayload(ev),
                activeStatus: "waiting_approval",
              }));
              break;
            case "run.approval.resolved":
              updatePane(pid, (p) => ({
                ...p,
                pendingApproval: null,
                activeStatus: "running",
              }));
              refreshApprovals = true;
              break;
            case "run.completed":
              updatePane(pid, (p) => ({
                ...p,
                turns: [
                  ...p.turns,
                  {
                    id: `asst_${ev.seq}`,
                    role: "assistant",
                    text: String(ev.payload.response_text ?? ""),
                  },
                ],
                activeThinking: "",
                activeText: "",
                activeStatus: "idle",
                activeRunId: null,
              }));
              refreshSessions = true;
              break;
            case "run.cancelled":
              updatePane(pid, (p) =>
                p.activeRunId === ev.run_id
                  ? { ...p, activeStatus: "idle", activeRunId: null }
                  : p,
              );
              nextMsg = "Run cancelled";
              break;
            case "run.failed":
              updatePane(pid, (p) => ({
                ...p,
                activeStatus: "failed",
                activeRunId: null,
              }));
              nextMsg = `Run failed: ${String(ev.payload.error ?? "unknown")}`;
              break;
            case "run.compacted":
              updatePane(pid, (p) => ({ ...p, compactedCount: p.compactedCount + 1 }));
              nextMsg = `Context compacted (${String(ev.payload.events_summarized ?? "?")} events -> ${String(ev.payload.summary_chars ?? "?")} chars)`;
              break;
            case "budget.warning":
              refreshBudgets = true;
              nextMsg = `Budget warning: ${String(ev.payload.reason ?? "")}`;
              break;
            case "budget.exceeded":
              refreshBudgets = true;
              nextMsg = `Budget exceeded: ${String(ev.payload.reason ?? "")}`;
              break;
            case "eval.progress":
              nextMsg = `Eval ${String(ev.payload.model ?? "")} ${String(ev.payload.cassette ?? "")}: ${ev.payload.passed ? "PASS" : "FAIL"}`;
              break;
            case "eval.completed":
              refreshEvals = true;
              nextMsg = `Eval completed: ${String(ev.payload.eval_run_id ?? "")}`;
              break;
          }
        }

        if (nextMsg !== undefined) setStatusMessage(nextMsg);
        if (refreshTraces) {
          listTraces(socketPath).then(setTraces).catch(() => {});
          refreshBudgets = true;
        }
        if (refreshSessions) {
          listSessions(socketPath).then(setSessions).catch(() => {});
        }
        if (refreshApprovals) {
          const apid = activePaneId();
          listApprovals(socketPath)
            .then((list) => updatePane(apid, (p) => ({ ...p, pendingApproval: list[0] ?? null })))
            .catch(() => {});
        }
        if (refreshBudgets) {
          const apid = activePaneId();
          const sesId = paneStatesRef.current[apid]?.sessionId;
          getBudgets(socketPath, sesId)
            .then((b) => updatePane(apid, (p) => ({ ...p, budgetSummary: formatBudget(b) })))
            .catch(() => {});
        }
        if (refreshEvals) {
          listEvals(socketPath).then(setEvalRuns).catch(() => {});
        }
      },
    });
    const unsubscribe = subscribeEvents(
      socketPath,
      0,
      (ev) => coalescer.push(ev),
      SUBSCRIBED_TOPICS,
    );
    return () => {
      unsubscribe();
      coalescer.dispose();
    };
  }, [socketPath, updatePane]);

  const handleRefreshModels = useCallback(() => {
    listProxyModels(initialHealth.proxy_listen)
      .then((list) => {
        setModels(list);
        if (list.length > 0) setStatusMessage(`Refreshed ${list.length} models from proxy`);
      })
      .catch(() => {});
  }, [initialHealth.proxy_listen]);

  const handleSelectModel = useCallback(
    (modelId: string, paneId?: string) => {
      const pid = paneId ?? activePaneId();
      setActiveModel(modelId);
      updatePane(pid, (p) => ({ ...p, modelOverride: modelId }));
      setStatusMessage(`Model set to ${modelId || "default"}`);
    },
    [updatePane],
  );

  const handleCyclePolicyProfile = useCallback(
    (paneId?: string) => {
      const pid = paneId ?? activePaneId();
      updatePane(pid, (p) => {
        const next = PROFILE_ORDER[(PROFILE_ORDER.indexOf(p.policyProfile) + 1) % PROFILE_ORDER.length]!;
        setStatusMessage(`Autonomy mode: ${next}`);
        return { ...p, policyProfile: next };
      });
    },
    [updatePane],
  );

  const handleNewSession = useCallback(
    (paneId?: string) => {
      const pid = paneId ?? activePaneId();
      updatePane(pid, (p) => ({ ...emptyPaneState(p.policyProfile), modelOverride: p.modelOverride }));
      setStatusMessage("Started new session");
    },
    [updatePane],
  );

  const handleClearTurns = useCallback(
    (paneId?: string) => {
      const pid = paneId ?? activePaneId();
      updatePane(pid, (p) => ({ ...p, turns: [], activeThinking: "", activeText: "" }));
      setStatusMessage("Transcript cleared");
    },
    [updatePane],
  );

  const handleCancelRun = useCallback(
    (paneId?: string) => {
      const pid = paneId ?? activePaneId();
      const rid = paneStatesRef.current[pid]?.activeRunId;
      if (!rid) return;
      cancelRun(socketPath, rid)
        .then(() => {
          updatePane(pid, (p) => ({ ...p, activeStatus: "idle", activeRunId: null }));
          setStatusMessage(`Cancelled run ${rid.slice(0, 10)}`);
        })
        .catch((err) => setStatusMessage(`Cancel failed: ${String(err)}`));
    },
    [socketPath, updatePane],
  );

  const handleSteerRun = useCallback(
    (message: string, mode: "inject" | "interrupt", paneId?: string) => {
      const pid = paneId ?? activePaneId();
      const rid = paneStatesRef.current[pid]?.activeRunId;
      if (!rid) {
        setStatusMessage("No active run to steer — sending as new prompt");
        return;
      }
      steerRun(socketPath, rid, message, mode)
        .then((res) => {
          setStatusMessage(`Steer [${res.mode}] accepted (${res.pending_count} pending)`);
        })
        .catch((err) => setStatusMessage(`Steer failed: ${String(err)}`));
    },
    [socketPath],
  );

  const handlePopQueued = useCallback(
    (paneId?: string): string | void => {
      const pid = paneId ?? activePaneId();
      const q = paneStatesRef.current[pid]?.queuedRuns ?? [];
      const last = q[q.length - 1];
      if (!last) return;
      cancelRun(socketPath, last.run_id)
        .then(() => {
          const seq = injectSeqRef.current++;
          updatePane(pid, (p) => ({
            ...p,
            queuedRuns: p.queuedRuns.filter((r) => r.run_id !== last.run_id),
            injectedDraft: { seq, text: last.prompt },
          }));
          setStatusMessage("Popped queued prompt to composer");
        })
        .catch((err) => setStatusMessage(`Pop failed: ${String(err)}`));
    },
    [socketPath, updatePane],
  );

  const handleClearQueue = useCallback(
    (paneId?: string) => {
      const pid = paneId ?? activePaneId();
      const sesId = paneStatesRef.current[pid]?.sessionId;
      if (!sesId) return;
      clearSessionQueue(socketPath, sesId)
        .then((res) => {
          updatePane(pid, (p) => ({ ...p, queuedRuns: [] }));
          setStatusMessage(`Cleared ${res.cleared_count} queued run(s)`);
        })
        .catch((err) => setStatusMessage(`Clear queue failed: ${String(err)}`));
    },
    [socketPath, updatePane],
  );

  const handleSubmitPrompt = useCallback(
    (prompt: string, paneId?: string) => {
      const pid = paneId ?? activePaneId();
      const trimmed = prompt.trim();
      const curState = paneStatesRef.current[pid] ?? emptyPaneState();
      if (trimmed === "/model") {
        setStatusMessage(`Current model: ${(curState.modelOverride ?? activeModel) || "default"}`);
        return;
      }
      if (trimmed.startsWith("/model ")) {
        const next = trimmed.slice("/model ".length).trim();
        handleSelectModel(!next || next === "default" ? "" : next, pid);
        return;
      }
      const chosenModel = (curState.modelOverride ?? activeModel) || undefined;
      if (curState.activeStatus !== "running") {
        updatePane(pid, (p) => ({ ...p, activeStatus: "running" }));
      }
      startRun(socketPath, {
        prompt,
        workspace_root: workspaceRoot,
        session_id: curState.sessionId,
        model: chosenModel,
        policy_profile: curState.policyProfile,
      })
        .then((res) => {
          sessionToPaneRef.current.set(res.session_id, pid);
          runToPaneRef.current.set(res.run_id, pid);
          updatePane(pid, (p) => ({
            ...p,
            sessionId: res.session_id,
            activeRunId: res.status === "queued" ? p.activeRunId : res.run_id,
            activeStatus: res.status === "queued" ? p.activeStatus : "running",
          }));
          setStatusMessage(
            res.status === "queued"
              ? `Queued run ${res.run_id.slice(0, 10)} (#${res.queue_position ?? "?"})`
              : `Started run ${res.run_id.slice(0, 10)}`,
          );
        })
        .catch((err) => {
          updatePane(pid, (p) => ({ ...p, activeStatus: "failed" }));
          setStatusMessage(`Run failed: ${String(err)}`);
        });
    },
    [socketPath, workspaceRoot, activeModel, handleSelectModel, updatePane],
  );

  const handleDecideApproval = useCallback(
    (approvalId: string, decision: "approve_once" | "approve_session" | "deny", paneId?: string) => {
      const pid = paneId ?? activePaneId();
      decideApproval(socketPath, approvalId, decision)
        .then((res) => {
          updatePane(pid, (p) => ({ ...p, pendingApproval: null }));
          setStatusMessage(`Approval ${res.approval_id.slice(0, 10)}: ${res.status}`);
          return listApprovals(socketPath).then((list) => {
            if (list.length > 0) updatePane(pid, (p) => ({ ...p, pendingApproval: list[0] ?? null }));
          });
        })
        .catch((err) => setStatusMessage(`Approval failed: ${String(err)}`));
    },
    [socketPath, updatePane],
  );

  const handleSaveLayout = useCallback((nextLayout: WorkspaceLayout, nextTheme: ThemeId) => {
    try {
      saveWorkspaceLayout({ version: 1, theme: nextTheme, layout: nextLayout });
      setStatusMessage("Saved workspace layout to layout.json");
    } catch (err) {
      setStatusMessage(`Layout save failed: ${String(err)}`);
    }
  }, []);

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
          setStatusMessage(`Saved cassette ${sum.cassette_sha256.slice(0, 12)} (${sum.redaction_count} redacted)`);
          return listTraces(socketPath).then(setTraces);
        })
        .catch((err) => setStatusMessage(`Save failed: ${String(err)}`));
    },
    [socketPath],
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
        setStatusMessage(
          `Replayed ${sha.slice(0, 12)} in ${res.duration_ms.toFixed(1)}ms (repairs: ${res.repairs.join(",") || "none"})`,
        );
      };
      run().catch((err) => setStatusMessage(`Replay failed: ${String(err)}`));
    },
    [socketPath],
  );

  const handleRunEval = useCallback(
    (suiteName: string, mode: "replay" | "live") => {
      runEval(socketPath, { suite_name: suiteName, mode })
        .then((rep) => {
          setActiveEvalDetail(rep);
          setStatusMessage(`Eval ${rep.eval_run_id.slice(0, 10)} completed (${rep.results.length} cases)`);
          return listEvals(socketPath).then(setEvalRuns);
        })
        .catch((err) => setStatusMessage(`Eval failed: ${String(err)}`));
    },
    [socketPath],
  );

  const handleExportEval = useCallback(
    (evalRunId: string) => {
      getEval(socketPath, evalRunId)
        .then((rep) => {
          setActiveEvalDetail(rep);
          setStatusMessage(`Loaded eval report ${rep.eval_run_id} (${rep.results.length} results)`);
        })
        .catch((err) => setStatusMessage(`Export failed: ${String(err)}`));
    },
    [socketPath],
  );

  return (
    <App
      health={initialHealth}
      sessions={sessions}
      activeModel={activeModel}
      models={models}
      workspaceRoot={workspaceRoot}
      traces={traces}
      selectedTraceDetail={detail}
      evalRuns={evalRuns}
      activeEvalDetail={activeEvalDetail}
      statusMessage={statusMessage}
      socketPath={socketPath}
      initialTab={initialTab}
      initialLayout={layout}
      initialTheme={theme}
      paneStates={paneStates}
      onLayoutChange={(nextL, nextT) => {
        setLayout(nextL);
        setTheme(nextT);
      }}
      onSaveLayout={handleSaveLayout}
      onThemeChange={setTheme}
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
  const workspaceRoot = process.env.BUILD_WORKING_DIRECTORY || process.cwd();
  const defaultSuites = path.join(workspaceRoot, "evals", "suites");
  const suitesDir = process.env.AID_SUITES_DIR || (fs.existsSync(defaultSuites) ? defaultSuites : undefined);

  const presetArg = parseFlag(args, "--preset");
  const themeArg = parseFlag(args, "--theme");
  const noRestore = args.includes("--no-restore");
  const saved = !noRestore && !presetArg ? loadWorkspaceLayout() : null;

  const chosenPreset: LayoutPreset =
    presetArg === "cockpit" || presetArg === "dual-agent" || presetArg === "trio" || presetArg === "single"
      ? presetArg
      : "single";
  const initialLayout = saved?.layout ?? createPresetLayout(chosenPreset);
  const initialTheme: ThemeId =
    themeArg === "ollie" || themeArg === "solar-forge"
      ? themeArg
      : saved?.theme ?? "solar-forge";

  const health = await ensureDaemon({ socketPath, dbPath, daemonBin, suitesDir });
  const [sessions, traces, approvals, evalRuns, models] = await Promise.all([
    listSessions(socketPath),
    listTraces(socketPath),
    listApprovals(socketPath),
    listEvals(socketPath),
    listProxyModels(health.proxy_listen),
  ]);

  render(
    <LiveShell
      socketPath={socketPath}
      workspaceRoot={workspaceRoot}
      initialModel={parseFlag(args, "--model") ?? process.env.AID_MODEL ?? ""}
      initialModels={models}
      initialHealth={health}
      initialSessions={sessions}
      initialTraces={traces}
      initialApprovals={approvals}
      initialEvals={evalRuns}
      initialTab={initialTabFromArgs(args)}
      initialLayout={initialLayout}
      initialTheme={initialTheme}
    />,
    { exitOnCtrlC: false },
  );
}

main().catch((err) => {
  console.error("aid tui:", err instanceof Error ? err.message : String(err));
  process.exit(1);
});
