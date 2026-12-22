import { Box, Text, useApp, useInput, useStdout } from "ink";
import React, { useCallback, useEffect, useRef, useState } from "react";
import type {
  ApprovalRequest,
  EvalRunDetail,
  EvalRunSummary,
  HealthResponse,
  ProxyModelInfo,
  ProxyTrace,
  ProxyTraceDetail,
  Session,
  SteerRecord,
  StepItem,
} from "../client/uds-client.js";
import {
  AgentWorkspace,
  type ComposerState,
  type PolicyProfile,
  type QueuedRunView,
  type TurnItem,
} from "./AgentWorkspace.js";
import { EvalRunner } from "./EvalRunner.js";
import { HelpModal } from "./HelpModal.js";
import {
  closePane,
  closeTab,
  createDefaultLayout,
  createPresetLayout,
  cyclePaneView,
  cycleTab,
  defaultTabTitle,
  detachPaneToNewTab,
  duplicateTab,
  equalizeSplits,
  findLeaf,
  focusDirection,
  getActiveTab,
  listLeaves,
  newTab,
  renameTab,
  resizePane,
  rotateSplit,
  selectTabByIndex,
  splitPane,
  swapPane,
  toggleZoom,
  type LayoutPreset,
  type PaneLeaf,
  type WorkspaceLayout,
} from "./layoutTree.js";
import { ModelPicker } from "./ModelPicker.js";
import { PaneLeaderBar, type PaneAction } from "./PaneLeaderBar.js";
import { ProxyInspector } from "./ProxyInspector.js";
import { SplitRenderer } from "./SplitRenderer.js";
import { Badge, Divider, ThemeContext, getTheme, type ThemeId } from "./theme.js";

export type ViewTab = "agent" | "proxy" | "eval";
type ModalKind = "models" | "help" | null;

export interface PaneAgentState {
  sessionId?: string;
  activeRunId?: string | null;
  turns: TurnItem[];
  activeThinking: string;
  activeText: string;
  activeStatus: string;
  pendingApproval: ApprovalRequest | null;
  steps: StepItem[];
  steers: SteerRecord[];
  queuedRuns: QueuedRunView[];
  compactedCount: number;
  budgetSummary: string;
  policyProfile: PolicyProfile;
  modelOverride?: string;
  injectedDraft?: { seq: number; text: string } | null;
}

export interface AppProps {
  health: HealthResponse;
  sessions: Session[];
  turns?: TurnItem[];
  activeThinking?: string;
  activeText?: string;
  activeStatus?: string;
  activeModel?: string;
  policyProfile?: PolicyProfile;
  steps?: StepItem[];
  steers?: SteerRecord[];
  queuedRuns?: QueuedRunView[];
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
  initialLayout?: WorkspaceLayout;
  initialTheme?: ThemeId;
  paneStates?: Record<string, PaneAgentState>;
  onLayoutChange?: (layout: WorkspaceLayout, theme: ThemeId) => void;
  onSaveLayout?: (layout: WorkspaceLayout, theme: ThemeId) => void;
  onThemeChange?: (theme: ThemeId) => void;
  onSubmitPrompt?: (prompt: string, paneId?: string) => void;
  onSteerRun?: (message: string, mode: "inject" | "interrupt", paneId?: string) => void;
  onPopQueued?: (paneId?: string) => QueuedRunView | string | void;
  onClearQueue?: (paneId?: string) => void;
  onCyclePolicyProfile?: (paneId?: string) => void;
  onCancelRun?: (paneId?: string) => void;
  onSelectModel?: (modelId: string, paneId?: string) => void;
  onRefreshModels?: () => void;
  onNewSession?: (paneId?: string) => void;
  onClearTurns?: (paneId?: string) => void;
  onDecideApproval?: (approvalId: string, decision: "approve_once" | "approve_session" | "deny", paneId?: string) => void;
  onSelectTrace?: (traceId: string) => void;
  onSaveCassette?: (traceId: string) => void;
  onReplayTrace?: (trace: ProxyTrace) => void;
  onRunEval?: (suiteName: string, mode: "replay" | "live") => void;
  onExportEval?: (evalRunId: string) => void;
}

const PROFILE_ORDER: PolicyProfile[] = ["default-strict", "auto-edit", "plan-readonly"];

function layoutForInitialTab(tab: ViewTab): WorkspaceLayout {
  const base = createDefaultLayout();
  if (tab === "proxy") return { ...base, activeTabId: "tab_2" };
  if (tab === "eval") return { ...base, activeTabId: "tab_3" };
  return base;
}

export function App({
  health,
  sessions,
  turns = [],
  activeThinking = "",
  activeText = "",
  activeStatus = "idle",
  activeModel = "",
  policyProfile = "default-strict",
  steps = [],
  steers = [],
  queuedRuns = [],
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
  initialLayout,
  initialTheme = "solar-forge",
  paneStates,
  onLayoutChange,
  onSaveLayout,
  onThemeChange,
  onSubmitPrompt,
  onSteerRun,
  onPopQueued,
  onClearQueue,
  onCyclePolicyProfile,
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
  const [layout, setLayout] = useState<WorkspaceLayout>(() => initialLayout ?? layoutForInitialTab(initialTab));
  const [themeId, setThemeId] = useState<ThemeId>(initialTheme);
  const [localProfile, setLocalProfile] = useState<PolicyProfile>(policyProfile);
  const [localStatusMsg, setLocalStatusMsg] = useState("");
  const [modal, setModal] = useState<ModalKind>(null);
  const [leaderOpen, setLeaderOpen] = useState(false);
  const [clearDraftSignal, setClearDraftSignal] = useState(0);

  const activeTab = getActiveTab(layout);
  const activeLeaf = findLeaf(activeTab.root, activeTab.activePaneId) ?? listLeaves(activeTab.root)[0]!;
  const activeView = activeLeaf.view;

  const composerStateRef = useRef<ComposerState>({
    typing: activeView === "agent" && !pendingApproval,
    slashCompleting: false,
    hasDraft: false,
  });
  const slashTabConsumedRef = useRef(false);
  const [composerTyping, setComposerTyping] = useState(activeView === "agent" && !pendingApproval);
  const { exit } = useApp();
  const { stdout } = useStdout();

  const th = getTheme(themeId);
  const tty = stdout as { columns?: number; rows?: number } | undefined;
  const termWidth = Math.max(80, Math.min(tty?.columns ?? 100, 160));
  const termHeight = tty?.rows ?? 32;
  const bodyHeight = Math.max(10, termHeight - 5);

  useEffect(() => {
    setLocalProfile(policyProfile);
  }, [policyProfile]);

  useEffect(() => {
    onLayoutChange?.(layout, themeId);
  }, [layout, themeId, onLayoutChange]);

  const activePaneState = paneStates?.[activeLeaf.id];
  const currentApproval = activePaneState ? activePaneState.pendingApproval : pendingApproval;
  const currentStatus = activePaneState ? activePaneState.activeStatus : activeStatus;
  const currentProfile = activePaneState ? activePaneState.policyProfile : localProfile;

  const handleComposerStateChange = useCallback((state: ComposerState) => {
    composerStateRef.current = state;
    setComposerTyping(state.typing);
  }, []);

  const applyTheme = useCallback(
    (next: ThemeId) => {
      setThemeId(next);
      onThemeChange?.(next);
      setLocalStatusMsg(`Theme: ${getTheme(next).name}`);
    },
    [onThemeChange],
  );

  const applyPreset = useCallback((preset: LayoutPreset) => {
    setLayout(createPresetLayout(preset));
    setLocalStatusMsg(`Layout preset: ${preset}`);
  }, []);

  const handlePaneAction = useCallback(
    (action: PaneAction) => {
      setLeaderOpen(false);
      switch (action.type) {
        case "split_right":
          setLayout((l) => splitPane(l, activeLeaf.id, "horizontal", activeLeaf.view));
          break;
        case "split_down":
          setLayout((l) => splitPane(l, activeLeaf.id, "vertical", activeLeaf.view));
          break;
        case "focus":
          setLayout((l) => focusDirection(l, action.dx, action.dy));
          break;
        case "resize":
          setLayout((l) => resizePane(l, activeLeaf.id, action.dx, action.dy));
          break;
        case "swap":
          setLayout((l) => swapPane(l, activeLeaf.id, 1, 0));
          break;
        case "rotate":
          setLayout((l) => rotateSplit(l, activeLeaf.id));
          break;
        case "equalize":
          setLayout((l) => equalizeSplits(l));
          break;
        case "zoom":
          setLayout((l) => toggleZoom(l));
          break;
        case "detach":
          setLayout((l) => detachPaneToNewTab(l, activeLeaf.id));
          break;
        case "close":
          setLayout((l) => closePane(l, activeLeaf.id));
          break;
        case "new_tab":
          setLayout((l) => newTab(l, "agent"));
          break;
        case "dup_tab":
          setLayout((l) => duplicateTab(l));
          break;
        case "cycle_tab":
          setLayout((l) => cycleTab(l, action.step));
          break;
        case "select_tab":
          setLayout((l) => selectTabByIndex(l, action.index));
          break;
        case "cycle_view":
          setLayout((l) => cyclePaneView(l, activeLeaf.id));
          break;
        case "cockpit":
          applyPreset("cockpit");
          break;
        case "save_layout":
          onSaveLayout?.(layout, themeId);
          setLocalStatusMsg("Saved workspace layout");
          break;
        case "toggle_theme":
          applyTheme(themeId === "solar-forge" ? "ollie" : "solar-forge");
          break;
        case "cancel":
          break;
      }
    },
    [activeLeaf.id, activeLeaf.view, applyPreset, applyTheme, layout, onSaveLayout, themeId],
  );

  const cycleLocalOrExternalProfile = useCallback(
    (paneId: string) => {
      if (onCyclePolicyProfile) {
        onCyclePolicyProfile(paneId);
      } else {
        setLocalProfile((p) => {
          const next = PROFILE_ORDER[(PROFILE_ORDER.indexOf(p) + 1) % PROFILE_ORDER.length]!;
          setLocalStatusMsg(`Autonomy mode: ${next}`);
          return next;
        });
      }
    },
    [onCyclePolicyProfile],
  );

  const handleSlashOrPrompt = useCallback(
    (prompt: string, paneId: string) => {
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
        const idx = layout.tabs.findIndex((t) => listLeaves(t.root).some((lf) => lf.view === "proxy"));
        if (idx >= 0) setLayout((l) => selectTabByIndex(l, idx));
        else setLayout((l) => newTab(l, "proxy"));
        return;
      }
      if (lower === "/eval") {
        const idx = layout.tabs.findIndex((t) => listLeaves(t.root).some((lf) => lf.view === "eval"));
        if (idx >= 0) setLayout((l) => selectTabByIndex(l, idx));
        else setLayout((l) => newTab(l, "eval"));
        return;
      }
      if (lower === "/new") {
        onNewSession?.(paneId);
        return;
      }
      if (lower === "/clear") {
        onClearTurns?.(paneId);
        return;
      }
      if (lower === "/clearqueue") {
        onClearQueue?.(paneId);
        return;
      }
      if (lower === "/pop") {
        onPopQueued?.(paneId);
        return;
      }
      if (lower.startsWith("/steer ")) {
        const msg = trimmed.slice(7).trim();
        if (msg) onSteerRun?.(msg, "inject", paneId);
        return;
      }
      if (lower.startsWith("/now ")) {
        const msg = trimmed.slice(5).trim();
        if (msg) onSteerRun?.(msg, "interrupt", paneId);
        return;
      }
      if (lower.startsWith("/queue ")) {
        const msg = trimmed.slice(7).trim();
        if (msg) onSubmitPrompt?.(msg, paneId);
        return;
      }
      if (lower.startsWith("/mode ")) {
        const arg = lower.slice(6).trim();
        const mapped: PolicyProfile | null =
          arg === "plan" || arg === "plan-readonly"
            ? "plan-readonly"
            : arg === "auto" || arg === "auto-edit"
              ? "auto-edit"
              : arg === "strict" || arg === "default-strict"
                ? "default-strict"
                : null;
        if (mapped) {
          setLocalProfile(mapped);
          setLocalStatusMsg(`Autonomy mode: ${mapped}`);
        } else {
          setLocalStatusMsg("Usage: /mode strict | auto-edit | plan");
        }
        return;
      }
      if (lower.startsWith("/split ")) {
        const arg = lower.slice(7).trim();
        if (arg.startsWith("d") || arg === "-" || arg.startsWith("v")) {
          setLayout((l) => splitPane(l, paneId, "vertical", "agent"));
        } else {
          setLayout((l) => splitPane(l, paneId, "horizontal", "agent"));
        }
        return;
      }
      if (lower.startsWith("/pane ")) {
        const arg = lower.slice(6).trim();
        if (arg === "zoom") setLayout((l) => toggleZoom(l));
        else if (arg === "close") setLayout((l) => closePane(l, paneId));
        else if (arg === "swap") setLayout((l) => swapPane(l, paneId, 1, 0));
        else if (arg === "rotate") setLayout((l) => rotateSplit(l, paneId));
        else if (arg === "equal" || arg === "equalize") setLayout((l) => equalizeSplits(l));
        else if (arg === "detach") setLayout((l) => detachPaneToNewTab(l, paneId));
        return;
      }
      if (lower.startsWith("/tab ")) {
        const rest = trimmed.slice(5).trim();
        const rLower = rest.toLowerCase();
        if (rLower === "new") setLayout((l) => newTab(l, "agent"));
        else if (rLower === "dup" || rLower === "duplicate") setLayout((l) => duplicateTab(l));
        else if (rLower === "close") setLayout((l) => closeTab(l));
        else if (rLower.startsWith("rename ")) setLayout((l) => renameTab(l, activeTab.id, rest.slice(7)));
        return;
      }
      if (lower.startsWith("/layout ")) {
        const arg = lower.slice(8).trim();
        if (arg === "save") {
          onSaveLayout?.(layout, themeId);
          setLocalStatusMsg("Saved workspace layout");
        } else if (arg === "single" || arg === "cockpit" || arg === "dual" || arg === "dual-agent" || arg === "trio") {
          applyPreset((arg === "dual" ? "dual-agent" : arg) as LayoutPreset);
        }
        return;
      }
      if (lower.startsWith("/theme ")) {
        const arg = lower.slice(7).trim();
        if (arg === "ollie" || arg === "solar-forge") {
          applyTheme(arg);
        } else {
          setLocalStatusMsg("Usage: /theme solar-forge | ollie");
        }
        return;
      }
      if (lower === "/quit") {
        exit();
        return;
      }
      onSubmitPrompt?.(prompt, paneId);
    },
    [
      activeTab.id,
      applyPreset,
      applyTheme,
      exit,
      layout,
      onClearQueue,
      onClearTurns,
      onNewSession,
      onPopQueued,
      onRefreshModels,
      onSaveLayout,
      onSteerRun,
      onSubmitPrompt,
      themeId,
    ],
  );

  const effectiveTyping = activeView === "agent" && composerTyping && !currentApproval && modal === null && !leaderOpen;

  useInput(
    (input, key) => {
      if (key.ctrl && input === "c") {
        if (activeView === "agent" && composerStateRef.current.hasDraft && !currentApproval && modal === null && !leaderOpen) {
          setClearDraftSignal((n) => n + 1);
          return;
        }
        if (currentStatus === "running" && onCancelRun) {
          onCancelRun(activeLeaf.id);
          return;
        }
        exit();
        return;
      }

      if (modal !== null || leaderOpen) {
        return;
      }

      if (key.ctrl && input === "p") {
        setLeaderOpen(true);
        return;
      }
      if (key.ctrl && input === "m") {
        onRefreshModels?.();
        setModal("models");
        return;
      }
      if (key.ctrl && input === "n") {
        onNewSession?.(activeLeaf.id);
        return;
      }
      if (key.tab && !key.shift) {
        if (slashTabConsumedRef.current) {
          slashTabConsumedRef.current = false;
          return;
        }
        if (activeView === "agent" && composerStateRef.current.slashCompleting) {
          return;
        }
        setLayout((l) => cycleTab(l, 1));
        return;
      }
      if (key.tab && key.shift && activeView !== "agent") {
        setLayout((l) => cycleTab(l, -1));
        return;
      }

      if (effectiveTyping) {
        return;
      }

      if (input >= "1" && input <= "9") {
        setLayout((l) => selectTabByIndex(l, Number(input) - 1));
      } else if (input === "m") {
        onRefreshModels?.();
        setModal("models");
      } else if (input === "?") {
        setModal("help");
      } else if (input === "q") {
        exit();
      }
    },
    { isActive: true },
  );

  const combinedStatus = statusMessage || localStatusMsg;
  const proxyBadgeCount = traces.length;

  const renderLeaf = (
    leaf: PaneLeaf,
    opts: { focused: boolean; width: number; height: number; multiPane: boolean },
  ): React.ReactElement => {
    const pState = paneStates?.[leaf.id];
    if (leaf.view === "proxy") {
      return (
        <ProxyInspector
          proxyListen={health.proxy_listen}
          lanes={health.lanes}
          traces={traces}
          selectedDetail={selectedTraceDetail}
          statusMessage={opts.focused ? combinedStatus : ""}
          innerWidth={opts.width}
          isActive={opts.focused && modal === null && !leaderOpen}
          onSelectTrace={onSelectTrace}
          onSaveCassette={onSaveCassette}
          onReplay={onReplayTrace}
        />
      );
    }
    if (leaf.view === "eval") {
      return (
        <EvalRunner
          runs={evalRuns}
          activeDetail={activeEvalDetail}
          statusMessage={opts.focused ? combinedStatus : ""}
          innerWidth={opts.width}
          isActive={opts.focused && modal === null && !leaderOpen}
          onRunEval={onRunEval}
          onExportEval={onExportEval}
        />
      );
    }
    return (
      <AgentWorkspace
        sessions={sessions}
        turns={pState ? pState.turns : turns}
        activeThinking={pState ? pState.activeThinking : activeThinking}
        activeText={pState ? pState.activeText : activeText}
        activeStatus={pState ? pState.activeStatus : activeStatus}
        activeModel={pState?.modelOverride ?? activeModel}
        policyProfile={pState ? pState.policyProfile : currentProfile}
        steps={pState ? pState.steps : steps}
        steers={pState ? pState.steers : steers}
        queuedRuns={pState ? pState.queuedRuns : queuedRuns}
        models={models}
        workspaceRoot={workspaceRoot}
        proxyListen={health.proxy_listen}
        pendingApproval={pState ? pState.pendingApproval : pendingApproval}
        statusMessage={opts.focused ? combinedStatus : ""}
        budgetSummary={pState ? pState.budgetSummary : budgetSummary}
        compactedCount={pState ? pState.compactedCount : compactedCount}
        viewportRows={Math.max(6, opts.height - 6)}
        innerWidth={opts.width}
        isActive={opts.focused && modal === null && !leaderOpen}
        multiPane={opts.multiPane}
        clearDraftSignal={opts.focused ? clearDraftSignal : 0}
        injectedDraft={pState?.injectedDraft ?? null}
        onComposerStateChange={opts.focused ? handleComposerStateChange : undefined}
        onSlashTabConsumed={
          opts.focused
            ? () => {
                slashTabConsumedRef.current = true;
              }
            : undefined
        }
        onSubmitPrompt={(p) => handleSlashOrPrompt(p, leaf.id)}
        onSteerRun={(msg, mode) => onSteerRun?.(msg, mode, leaf.id)}
        onPopQueued={() => onPopQueued?.(leaf.id)}
        onClearQueue={() => onClearQueue?.(leaf.id)}
        onCyclePolicyProfile={() => cycleLocalOrExternalProfile(leaf.id)}
        onCancelRun={() => onCancelRun?.(leaf.id)}
        onDecideApproval={(id, dec) => onDecideApproval?.(id, dec, leaf.id)}
        onOpenModelPicker={() => {
          onRefreshModels?.();
          setModal("models");
        }}
        onOpenHelp={() => setModal("help")}
      />
    );
  };

  const footerHints =
    modal === "models"
      ? "[↑/↓] select  [Enter] pick  [r] refresh  [Esc] close"
      : modal === "help"
        ? "[Esc/Enter/?/q] close"
        : activeView === "agent"
          ? effectiveTyping
            ? "[Tab] tabs  [Ctrl+P] panes  [Ctrl+G] send  [Ctrl+M] models  [Esc] nav/cancel"
            : "[p/Enter] type  [1-9/Tab] tabs  [Ctrl+P] panes  [m] models  [?] help  [q] detach"
          : activeView === "proxy"
            ? "[j/k] select  [c] cassette  [r] replay  [Ctrl+P] panes  [?] help  [q] detach"
            : "[j/k] select  [Enter] diffs  [f] failing  [R] run  [Ctrl+P] panes  [q] detach";

  return (
    <ThemeContext.Provider value={th}>
      <Box flexDirection="column" width={termWidth} paddingX={1}>
        {/* Top Cockpit Bar (frameless Solar Forge / Ollie) */}
        <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
          <Box gap={1} flexWrap="wrap">
            <Text bold color={th.gold}>
              ✦ aid v{health.version}
            </Text>
            {layout.tabs.map((t, idx) => {
              const active = t.id === layout.activeTabId;
              const baseLabel = defaultTabTitle(t);
              const withCount =
                baseLabel === "Proxy" && proxyBadgeCount > 0
                  ? `Proxy (${proxyBadgeCount})`
                  : baseLabel;
              return (
                <Badge
                  key={t.id}
                  label={`${idx + 1}:${withCount}`}
                  color={active ? th.gold : th.subtext}
                  bg={active ? th.activeBg : th.pillBg}
                  bold={active}
                />
              );
            })}
            {activeTab.zoomed && (
              <Badge label="ZOOM" color={th.vermilion} bg={th.pillBg} bold />
            )}
          </Box>
          <Box gap={1}>
            <Text color={health.status === "ok" ? th.emerald : th.rose} bold>
              ● {health.status} | PID {health.pid} | DB v{health.db_schema_version}
            </Text>
          </Box>
        </Box>

        <Divider width={termWidth - 2} />

        {/* Active Tab Split Tree / Modal Overlay */}
        <Box marginY={1} flexDirection="column">
          {modal === "models" ? (
            <ModelPicker
              models={models}
              activeModel={activePaneState?.modelOverride ?? activeModel}
              isActive={modal === "models"}
              onSelect={(id) => onSelectModel?.(id, activeLeaf.id)}
              onRefresh={() => onRefreshModels?.()}
              onClose={() => setModal(null)}
            />
          ) : modal === "help" ? (
            <HelpModal
              proxyListen={health.proxy_listen}
              isActive={modal === "help"}
              onClose={() => setModal(null)}
            />
          ) : (
            <SplitRenderer
              tab={activeTab}
              width={termWidth - 2}
              height={bodyHeight}
              renderLeaf={renderLeaf}
            />
          )}
        </Box>

        <Divider width={termWidth - 2} />

        {/* Bottom Dock / Leader Bar */}
        {leaderOpen ? (
          <PaneLeaderBar isActive={leaderOpen} onAction={handlePaneAction} />
        ) : (
          <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
            <Text color={th.muted}>{footerHints}</Text>
            <Text color={th.muted}>
              {th.name} · sock: {socketPath}
            </Text>
          </Box>
        )}
      </Box>
    </ThemeContext.Provider>
  );
}
