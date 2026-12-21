import { Box, Text, useApp, useInput } from "ink";
import React, { useState } from "react";
import type {
  ApprovalRequest,
  EvalRunDetail,
  EvalRunSummary,
  HealthResponse,
  ProxyTrace,
  ProxyTraceDetail,
  Session,
} from "../client/uds-client.js";
import { AgentWorkspace, type TurnItem } from "./AgentWorkspace.js";
import { EvalRunner } from "./EvalRunner.js";
import { ProxyInspector } from "./ProxyInspector.js";

export type ViewTab = "agent" | "proxy" | "eval";

export interface AppProps {
  health: HealthResponse;
  sessions: Session[];
  turns?: TurnItem[];
  activeThinking?: string;
  activeText?: string;
  activeStatus?: string;
  pendingApproval?: ApprovalRequest | null;
  budgetSummary?: string;
  compactedCount?: number;
  traces?: ProxyTrace[];
  selectedTraceDetail?: ProxyTraceDetail | null;
  evalRuns?: EvalRunSummary[];
  activeEvalDetail?: EvalRunDetail | null;
  statusMessage?: string;
  socketPath: string;
  initialTab?: ViewTab;
  onSubmitPrompt?: (prompt: string) => void;
  onDecideApproval?: (approvalId: string, decision: "approve_once" | "approve_session" | "deny") => void;
  onSelectTrace?: (traceId: string) => void;
  onSaveCassette?: (traceId: string) => void;
  onReplayTrace?: (trace: ProxyTrace) => void;
  onRunEval?: (suiteName: string, mode: "replay" | "live") => void;
  onExportEval?: (evalRunId: string) => void;
}

export function App({
  health,
  sessions,
  turns = [],
  activeThinking = "",
  activeText = "",
  activeStatus = "idle",
  pendingApproval = null,
  budgetSummary = "",
  compactedCount = 0,
  traces = [],
  selectedTraceDetail = null,
  evalRuns = [],
  activeEvalDetail = null,
  statusMessage = "",
  socketPath,
  initialTab = "agent",
  onSubmitPrompt,
  onDecideApproval,
  onSelectTrace,
  onSaveCassette,
  onReplayTrace,
  onRunEval,
  onExportEval,
}: AppProps): React.ReactElement {
  const [tab, setTab] = useState<ViewTab>(initialTab);
  const [isTyping, setIsTyping] = useState(false);
  const { exit } = useApp();

  useInput(
    (input) => {
      if (input === "1") setTab("agent");
      else if (input === "2") setTab("proxy");
      else if (input === "3") setTab("eval");
      else if (input === "q") exit();
    },
    { isActive: !isTyping },
  );

  const tabLabel = (id: ViewTab, idx: string, name: string): React.ReactElement => {
    const active = tab === id;
    return (
      <Text bold={active} color={active ? "cyan" : "gray"}>
        {active ? `[${idx}:${name}]` : ` ${idx}:${name} `}
      </Text>
    );
  };

  return (
    <Box flexDirection="column" borderStyle="round" borderColor="blue" paddingX={1}>
      <Box justifyContent="space-between">
        <Box gap={1}>
          <Text bold color="white">
            aid v{health.version}
          </Text>
          <Text color="gray">|</Text>
          {tabLabel("agent", "1", "Agent")}
          {tabLabel("proxy", "2", "Proxy")}
          {tabLabel("eval", "3", "Eval")}
        </Box>
        <Text color="green">
          PID {health.pid} | DB v{health.db_schema_version}
        </Text>
      </Box>

      <Box marginY={1} flexDirection="column">
        {tab === "agent" && (
          <AgentWorkspace
            sessions={sessions}
            turns={turns}
            activeThinking={activeThinking}
            activeText={activeText}
            activeStatus={activeStatus}
            pendingApproval={pendingApproval}
            statusMessage={statusMessage}
            budgetSummary={budgetSummary}
            compactedCount={compactedCount}
            isActive={tab === "agent"}
            onComposerModeChange={setIsTyping}
            onSubmitPrompt={onSubmitPrompt}
            onDecideApproval={onDecideApproval}
          />
        )}

        {tab === "proxy" && (
          <ProxyInspector
            proxyListen={health.proxy_listen}
            lanes={health.lanes}
            traces={traces}
            selectedDetail={selectedTraceDetail}
            statusMessage={statusMessage}
            isActive={tab === "proxy"}
            onSelectTrace={onSelectTrace}
            onSaveCassette={onSaveCassette}
            onReplay={onReplayTrace}
          />
        )}

        {tab === "eval" && (
          <EvalRunner
            runs={evalRuns}
            activeDetail={activeEvalDetail}
            statusMessage={statusMessage}
            isActive={tab === "eval"}
            onRunEval={onRunEval}
            onExportEval={onExportEval}
          />
        )}
      </Box>

      <Box justifyContent="space-between">
        <Text color="gray">sock: {socketPath}</Text>
        <Text color={health.status === "ok" ? "green" : "red"}>
          status: {health.status} | [1/2/3] views | [q] detach
        </Text>
      </Box>
    </Box>
  );
}
