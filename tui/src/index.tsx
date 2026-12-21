import fs from "node:fs";
import path from "node:path";
import { render } from "ink";
import React, { useCallback, useEffect, useRef, useState } from "react";
import { EventCoalescer } from "./client/coalescer.js";
import {
  cancelRun,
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
} from "./client/uds-client.js";
import type { TurnItem } from "./views/AgentWorkspace.js";
import { App, type ViewTab } from "./views/App.js";

const SUBSCRIBED_TOPICS = [
  "proxy.trace.done",
  "run.started",
  "run.thinking",
  "run.token",
  "run.tool.called",
  "run.tool.result",
  "run.approval.required",
  "run.approval.resolved",
  "run.completed",
  "run.failed",
  "run.compacted",
  "budget.warning",
  "budget.exceeded",
  "eval.progress",
  "eval.completed",
];

function initialTabFromArgs(args: string[]): ViewTab {
  if (args.includes("inspect")) return "proxy";
  if (args.includes("eval")) return "eval";
  return "agent";
}

function initialModelFromArgs(args: string[]): string {
  for (let i = 0; i < args.length; i++) {
    const arg = args[i] ?? "";
    if (arg === "--model" && args[i + 1]) {
      return args[i + 1] ?? "";
    }
    if (arg.startsWith("--model=")) {
      return arg.slice("--model=".length);
    }
  }
  return process.env.AID_MODEL || "";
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
}: LiveShellProps): React.ReactElement {
  const [sessions, setSessions] = useState<Session[]>(initialSessions);
  const [traces, setTraces] = useState<ProxyTrace[]>(initialTraces);
  const [evalRuns, setEvalRuns] = useState<EvalRunSummary[]>(initialEvals);
  const [activeEvalDetail, setActiveEvalDetail] = useState<EvalRunDetail | null>(null);
  const [detail, setDetail] = useState<ProxyTraceDetail | null>(null);
  const [models, setModels] = useState<ProxyModelInfo[]>(initialModels);
  const [statusMessage, setStatusMessage] = useState("");
  const [turns, setTurns] = useState<TurnItem[]>([]);
  const [activeThinking, setActiveThinking] = useState("");
  const [activeText, setActiveText] = useState("");
  const [activeStatus, setActiveStatus] = useState(
    initialApprovals.length > 0 ? "waiting_approval" : "idle",
  );
  const [pendingApproval, setPendingApproval] = useState<ApprovalRequest | null>(
    initialApprovals[0] ?? null,
  );
  const [activeSessionId, setActiveSessionId] = useState<string | undefined>(undefined);
  const [activeModel, setActiveModel] = useState(initialModel);
  const [activeRunId, setActiveRunId] = useState<string | null>(null);
  const activeSessionRef = useRef<string | undefined>(undefined);
  activeSessionRef.current = activeSessionId;
  const activeRunIdRef = useRef<string | null>(null);
  activeRunIdRef.current = activeRunId;
  const [compactedCount, setCompactedCount] = useState(0);
  const [budgetSummary, setBudgetSummary] = useState("");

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
        let compactInc = 0;
        const newTurns: TurnItem[] = [];
        let thinkDelta = "";
        let textDelta = "";
        let resetActive = false;
        let clearActive = false;
        let nextStatus: string | undefined;
        let nextApproval: ApprovalRequest | null | undefined;
        let nextMsg: string | undefined;
        let nextRunId: string | null | undefined;

        for (const ev of batch) {
          switch (ev.topic) {
            case "proxy.trace.done":
              refreshTraces = true;
              break;
            case "run.started":
              nextStatus = "running";
              resetActive = true;
              if (ev.run_id) nextRunId = ev.run_id;
              if (ev.payload.prompt) {
                newTurns.push({
                  id: `run_${ev.seq}`,
                  role: "user",
                  text: String(ev.payload.prompt),
                });
              }
              break;
            case "run.thinking":
              thinkDelta += String(ev.payload.delta ?? "");
              break;
            case "run.token":
              textDelta += String(ev.payload.delta ?? "");
              break;
            case "run.tool.called":
              newTurns.push({
                id: `tool_call_${ev.seq}`,
                role: "tool",
                text: `${String(ev.payload.tool_name ?? "")} [${String(ev.payload.capability_tier ?? "unknown")}] ${String(ev.payload.args_summary ?? "")}`,
              });
              break;
            case "run.tool.result":
              newTurns.push({
                id: `tool_res_${ev.seq}`,
                role: "tool",
                text: `${String(ev.payload.tool_name ?? "")} -> ${String(ev.payload.status ?? "")}: ${String(ev.payload.summary ?? "")}`,
              });
              break;
            case "run.approval.required":
              nextApproval = approvalFromPayload(ev);
              nextStatus = "waiting_approval";
              break;
            case "run.approval.resolved":
              nextApproval = null;
              nextStatus = "running";
              refreshApprovals = true;
              break;
            case "run.completed":
              newTurns.push({
                id: `asst_${ev.seq}`,
                role: "assistant",
                text: String(ev.payload.response_text ?? ""),
              });
              clearActive = true;
              nextStatus = "idle";
              nextRunId = null;
              refreshSessions = true;
              break;
            case "run.failed":
              nextStatus = "failed";
              nextRunId = null;
              nextMsg = `Run failed: ${String(ev.payload.error ?? "unknown")}`;
              break;
            case "run.compacted":
              compactInc += 1;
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

        if (compactInc > 0) {
          setCompactedCount((prev) => prev + compactInc);
        }

        if (newTurns.length > 0) {
          setTurns((prev) => [...prev, ...newTurns]);
        }
        if (resetActive) {
          setActiveThinking(thinkDelta);
          setActiveText(textDelta);
        } else if (clearActive) {
          setActiveThinking("");
          setActiveText("");
        } else {
          if (thinkDelta) setActiveThinking((prev) => prev + thinkDelta);
          if (textDelta) setActiveText((prev) => prev + textDelta);
        }
        if (nextStatus !== undefined) setActiveStatus(nextStatus);
        if (nextRunId !== undefined) setActiveRunId(nextRunId);
        if (nextApproval !== undefined) setPendingApproval(nextApproval);
        if (nextMsg !== undefined) setStatusMessage(nextMsg);

        if (refreshTraces) {
          listTraces(socketPath).then(setTraces).catch(() => {});
          refreshBudgets = true;
        }
        if (refreshSessions) {
          listSessions(socketPath).then(setSessions).catch(() => {});
        }
        if (refreshApprovals) {
          listApprovals(socketPath)
            .then((list) => setPendingApproval(list[0] ?? null))
            .catch(() => {});
        }
        if (refreshBudgets) {
          getBudgets(socketPath, activeSessionRef.current)
            .then((b) => setBudgetSummary(formatBudget(b)))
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
  }, [socketPath]);

  const handleRefreshModels = useCallback(() => {
    listProxyModels(initialHealth.proxy_listen)
      .then((list) => {
        setModels(list);
        if (list.length > 0) {
          setStatusMessage(`Refreshed ${list.length} models from proxy`);
        }
      })
      .catch(() => {});
  }, [initialHealth.proxy_listen]);

  const handleSelectModel = useCallback((modelId: string) => {
    setActiveModel(modelId);
    setStatusMessage(`Model set to ${modelId || "default"}`);
  }, []);

  const handleNewSession = useCallback(() => {
    setActiveSessionId(undefined);
    setTurns([]);
    setActiveThinking("");
    setActiveText("");
    setActiveStatus("idle");
    setActiveRunId(null);
    setPendingApproval(null);
    setStatusMessage("Started new session");
  }, []);

  const handleClearTurns = useCallback(() => {
    setTurns([]);
    setActiveThinking("");
    setActiveText("");
    setStatusMessage("Transcript cleared");
  }, []);

  const handleCancelRun = useCallback(() => {
    const rid = activeRunIdRef.current;
    if (!rid) return;
    cancelRun(socketPath, rid)
      .then(() => {
        setActiveStatus("idle");
        setActiveRunId(null);
        setStatusMessage(`Cancelled run ${rid.slice(0, 10)}`);
      })
      .catch((err) => setStatusMessage(`Cancel failed: ${String(err)}`));
  }, [socketPath]);

  const handleSubmitPrompt = useCallback(
    (prompt: string) => {
      const trimmed = prompt.trim();
      if (trimmed === "/model") {
        setStatusMessage(`Current model: ${activeModel || "default"}`);
        return;
      }
      if (trimmed.startsWith("/model ")) {
        const next = trimmed.slice("/model ".length).trim();
        if (!next || next === "default") {
          setActiveModel("");
          setStatusMessage("Model set to default");
        } else {
          setActiveModel(next);
          setStatusMessage(`Model set to ${next}`);
        }
        return;
      }
      setActiveStatus("running");
      startRun(socketPath, {
        prompt,
        workspace_root: workspaceRoot,
        session_id: activeSessionId,
        model: activeModel || undefined,
      })
        .then((res) => {
          setActiveSessionId(res.session_id);
          setActiveRunId(res.run_id);
          setStatusMessage(`Started run ${res.run_id}`);
        })
        .catch((err) => {
          setActiveStatus("failed");
          setActiveRunId(null);
          setStatusMessage(`Run failed: ${String(err)}`);
        });
    },
    [socketPath, workspaceRoot, activeSessionId, activeModel],
  );

  const handleDecideApproval = useCallback(
    (approvalId: string, decision: "approve_once" | "approve_session" | "deny") => {
      decideApproval(socketPath, approvalId, decision)
        .then((res) => {
          setPendingApproval(null);
          setStatusMessage(`Approval ${res.approval_id.slice(0, 10)}: ${res.status}`);
          return listApprovals(socketPath).then((list) => {
            if (list.length > 0) setPendingApproval(list[0] ?? null);
          });
        })
        .catch((err) => setStatusMessage(`Approval failed: ${String(err)}`));
    },
    [socketPath],
  );

  const handleSelectTrace = useCallback(
    (traceId: string) => {
      getTrace(socketPath, traceId)
        .then(setDetail)
        .catch(() => setDetail(null));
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
      turns={turns}
      activeThinking={activeThinking}
      activeText={activeText}
      activeStatus={activeStatus}
      activeModel={activeModel}
      models={models}
      workspaceRoot={workspaceRoot}
      pendingApproval={pendingApproval}
      budgetSummary={budgetSummary}
      compactedCount={compactedCount}
      traces={traces}
      selectedTraceDetail={detail}
      evalRuns={evalRuns}
      activeEvalDetail={activeEvalDetail}
      statusMessage={statusMessage}
      socketPath={socketPath}
      initialTab={initialTab}
      onSubmitPrompt={handleSubmitPrompt}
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
      initialModel={initialModelFromArgs(args)}
      initialModels={models}
      initialHealth={health}
      initialSessions={sessions}
      initialTraces={traces}
      initialApprovals={approvals}
      initialEvals={evalRuns}
      initialTab={initialTabFromArgs(args)}
    />,
    { exitOnCtrlC: false },
  );
}

main().catch((err) => {
  console.error("aid tui:", err instanceof Error ? err.message : String(err));
  process.exit(1);
});
