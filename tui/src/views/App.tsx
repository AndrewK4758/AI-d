import { Box, Text, useApp, useInput, useStdout } from "ink";
import React, { useCallback, useRef, useState } from "react";
import type {
  ApprovalRequest,
  EvalRunDetail,
  EvalRunSummary,
  HealthResponse,
  ProxyModelInfo,
  ProxyTrace,
  ProxyTraceDetail,
  Session,
} from "../client/uds-client.js";
import { AgentWorkspace, type ComposerState, type TurnItem } from "./AgentWorkspace.js";
import { EvalRunner } from "./EvalRunner.js";
import { HelpModal } from "./HelpModal.js";
import { ModelPicker } from "./ModelPicker.js";
import { ProxyInspector } from "./ProxyInspector.js";
import { Badge, Divider, palette } from "./theme.js";

export type ViewTab = "agent" | "proxy" | "eval";
type ModalKind = "models" | "help" | null;

const TAB_ORDER: ViewTab[] = ["agent", "proxy", "eval"];

export interface AppProps {
  health: HealthResponse;
  sessions: Session[];
  turns?: TurnItem[];
  activeThinking?: string;
  activeText?: string;
  activeStatus?: string;
  activeModel?: string;
  models?: ProxyModelInfo[];
  workspaceRoot?: string;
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
  onCancelRun?: () => void;
  onSelectModel?: (modelId: string) => void;
  onRefreshModels?: () => void;
  onNewSession?: () => void;
  onClearTurns?: () => void;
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
  activeModel = "",
  models = [],
  workspaceRoot = "",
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
  onCancelRun,
  onSelectModel,
  onRefreshModels,
  onNewSession,
  onClearTurns,
  onDecideApproval,
  onSelectTrace,
  onSaveCassette,
  onReplayTrace,
  onRunEval,
  onExportEval,
}: AppProps): React.ReactElement {
  const [tab, setTab] = useState<ViewTab>(initialTab);
  const [modal, setModal] = useState<ModalKind>(null);
  const [clearDraftSignal, setClearDraftSignal] = useState(0);
  const composerStateRef = useRef<ComposerState>({
    typing: initialTab === "agent" && !pendingApproval,
    slashCompleting: false,
    hasDraft: false,
  });
  const slashTabConsumedRef = useRef(false);
  const [composerTyping, setComposerTyping] = useState(initialTab === "agent" && !pendingApproval);
  const { exit } = useApp();
  const { stdout } = useStdout();

  const tty = stdout as { columns?: number; rows?: number } | undefined;
  const termWidth = Math.max(80, Math.min(tty?.columns ?? 100, 140));
  const termHeight = tty?.rows ?? 32;
  const innerWidth = termWidth - 4;
  const viewportRows = Math.max(6, termHeight - 12);

  const handleComposerStateChange = useCallback((state: ComposerState) => {
    composerStateRef.current = state;
    setComposerTyping(state.typing);
  }, []);

  const handleSlashOrPrompt = useCallback(
    (prompt: string) => {
      const trimmed = prompt.trim();
      const lower = trimmed.toLowerCase();
      if (lower === "/models") {
        onRefreshModels?.();
        setModal("models");
        return;
      }
      if (lower === "/help") {
        setModal("help");
        return;
      }
      if (lower === "/proxy") {
        setTab("proxy");
        return;
      }
      if (lower === "/eval") {
        setTab("eval");
        return;
      }
      if (lower === "/new") {
        onNewSession?.();
        return;
      }
      if (lower === "/clear") {
        onClearTurns?.();
        return;
      }
      if (lower === "/quit") {
        exit();
        return;
      }
      onSubmitPrompt?.(prompt);
    },
    [onRefreshModels, onNewSession, onClearTurns, onSubmitPrompt, exit],
  );

  const effectiveTyping = tab === "agent" && composerTyping && !pendingApproval && modal === null;

  useInput(
    (input, key) => {
      if (key.ctrl && input === "c") {
        if (tab === "agent" && composerStateRef.current.hasDraft && !pendingApproval && modal === null) {
          setClearDraftSignal((n) => n + 1);
          return;
        }
        if (activeStatus === "running" && onCancelRun) {
          onCancelRun();
          return;
        }
        exit();
        return;
      }

      if (modal !== null) {
        return;
      }

      if (key.ctrl && input === "m") {
        onRefreshModels?.();
        setModal("models");
        return;
      }
      if (key.ctrl && input === "n") {
        onNewSession?.();
        return;
      }
      if (key.tab) {
        if (slashTabConsumedRef.current) {
          slashTabConsumedRef.current = false;
          return;
        }
        if (tab === "agent" && composerStateRef.current.slashCompleting) {
          return;
        }
        const curIdx = TAB_ORDER.indexOf(tab);
        const step = key.shift ? -1 : 1;
        const nextIdx = (curIdx + step + TAB_ORDER.length) % TAB_ORDER.length;
        const nextTab = TAB_ORDER[nextIdx] ?? "agent";
        setTab(nextTab);
        return;
      }

      if (effectiveTyping) {
        return;
      }

      if (input === "1") setTab("agent");
      else if (input === "2") setTab("proxy");
      else if (input === "3") setTab("eval");
      else if (input === "m") {
        onRefreshModels?.();
        setModal("models");
      } else if (input === "?") setModal("help");
      else if (input === "q") exit();
    },
    { isActive: true },
  );

  const tabPill = (id: ViewTab, idx: string, name: string): React.ReactElement => {
    const active = tab === id;
    return (
      <Badge
        label={`${idx} ${name}`}
        color={active ? palette.accent : palette.subtext}
        bg={active ? palette.activeBg : palette.pillBg}
        bold={active}
      />
    );
  };

  const footerHints =
    modal === "models"
      ? "[↑/↓] select  [Enter] pick  [r] refresh  [Esc] close"
      : modal === "help"
        ? "[Esc/Enter/?/q] close"
        : tab === "agent"
          ? effectiveTyping
            ? "[Tab] views  [Ctrl+M] models  [Ctrl+T] thinking  [Ctrl+N] new  [Esc] nav"
            : "[p/Enter] type  [1/2/3/Tab] views  [m] models  [?] help  [q] detach"
          : tab === "proxy"
            ? "[j/k] select  [c] cassette  [r] replay  [Tab] views  [?] help  [q] detach"
            : "[j/k] select  [Enter] diffs  [f] failing  [R] run  [Tab] views  [q] detach";

  const proxyTabLabel = traces.length > 0 ? `Proxy (${traces.length})` : "Proxy";

  return (
    <Box
      flexDirection="column"
      borderStyle="round"
      borderColor={palette.border}
      paddingX={1}
      width={termWidth}
    >
      {/* Header Bar */}
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Box gap={1} flexWrap="wrap">
          <Text bold color={palette.accent}>
            ✦ aid v{health.version}
          </Text>
          {tabPill("agent", "1", "Agent")}
          {tabPill("proxy", "2", proxyTabLabel)}
          {tabPill("eval", "3", "Eval")}
        </Box>
        <Box gap={1}>
          <Text color={health.status === "ok" ? palette.emerald : palette.rose} bold>
            ● {health.status} | PID {health.pid} | DB v{health.db_schema_version}
          </Text>
        </Box>
      </Box>

      <Divider width={innerWidth} />

      {/* Main Content / Modals */}
      <Box marginY={1} flexDirection="column">
        {modal === "models" ? (
          <ModelPicker
            models={models}
            activeModel={activeModel}
            isActive={modal === "models"}
            onSelect={(id) => onSelectModel?.(id)}
            onRefresh={() => onRefreshModels?.()}
            onClose={() => setModal(null)}
          />
        ) : modal === "help" ? (
          <HelpModal
            proxyListen={health.proxy_listen}
            isActive={modal === "help"}
            onClose={() => setModal(null)}
          />
        ) : tab === "agent" ? (
          <AgentWorkspace
            sessions={sessions}
            turns={turns}
            activeThinking={activeThinking}
            activeText={activeText}
            activeStatus={activeStatus}
            activeModel={activeModel}
            models={models}
            workspaceRoot={workspaceRoot}
            proxyListen={health.proxy_listen}
            pendingApproval={pendingApproval}
            statusMessage={statusMessage}
            budgetSummary={budgetSummary}
            compactedCount={compactedCount}
            viewportRows={viewportRows}
            innerWidth={innerWidth}
            isActive={tab === "agent" && modal === null}
            clearDraftSignal={clearDraftSignal}
            onComposerStateChange={handleComposerStateChange}
            onSlashTabConsumed={() => {
              slashTabConsumedRef.current = true;
            }}
            onSubmitPrompt={handleSlashOrPrompt}
            onCancelRun={onCancelRun}
            onDecideApproval={onDecideApproval}
            onOpenModelPicker={() => {
              onRefreshModels?.();
              setModal("models");
            }}
            onOpenHelp={() => setModal("help")}
          />
        ) : tab === "proxy" ? (
          <ProxyInspector
            proxyListen={health.proxy_listen}
            lanes={health.lanes}
            traces={traces}
            selectedDetail={selectedTraceDetail}
            statusMessage={statusMessage}
            innerWidth={innerWidth}
            isActive={tab === "proxy" && modal === null}
            onSelectTrace={onSelectTrace}
            onSaveCassette={onSaveCassette}
            onReplay={onReplayTrace}
          />
        ) : (
          <EvalRunner
            runs={evalRuns}
            activeDetail={activeEvalDetail}
            statusMessage={statusMessage}
            innerWidth={innerWidth}
            isActive={tab === "eval" && modal === null}
            onRunEval={onRunEval}
            onExportEval={onExportEval}
          />
        )}
      </Box>

      <Divider width={innerWidth} />

      {/* Footer Keybind Legend & Socket */}
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Text color={palette.muted}>{footerHints}</Text>
        <Text color={palette.muted}>sock: {socketPath}</Text>
      </Box>
    </Box>
  );
}
