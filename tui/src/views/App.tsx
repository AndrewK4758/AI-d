import os from "node:os";
import path from "node:path";
import { Box, Text, useApp, useInput, useStdout } from "ink";
import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type {
  ApprovalRequest,
  ConfigResponse,
  ContextDir,
  EvalRunDetail,
  EvalRunSummary,
  HealthResponse,
  JetBrainsCandidate,
  MCPProbeResult,
  MCPServerSpec,
  ProxyModelInfo,
  ProxyTrace,
  ProxyTraceDetail,
  Session,
  SteerRecord,
  StepItem,
  UpdateConfigRequest,
} from "../client/uds-client.js";
import {
  DEFAULT_SAMPLING_PREFS,
  type ModelSamplingPrefs,
  type TranscriptViewMode,
} from "../client/ui-store.js";
import {
  AgentWorkspace,
  type ComposerState,
  type PolicyProfile,
  type QueuedRunView,
  type TurnItem,
} from "./AgentWorkspace.js";
import {
  extractLastCodeBlock,
  formatTranscriptForCopy,
  writeClipboard,
} from "./clipboard.js";
import { shortenHome } from "./columns.js";
import { CommandPalette, type PaletteCommand } from "./CommandPalette.js";
import { EvalRunner } from "./EvalRunner.js";
import { HelpModal } from "./HelpModal.js";
import { InstancesHome } from "./InstancesHome.js";
import { isAltBracketLeft, isAltBracketRight, isAltH } from "./keys.js";
import type { GraphicsMode } from "./kittyGraphics.js";
import { useTerminalSize } from "./layout.js";
import { MessagesDialog } from "./MessagesDialog.js";
import { ModelPicker } from "./ModelPicker.js";
import { TraceDetailModal } from "./TraceDetailModal.js";
import {
  isMouseSequence,
  useMouseTracking,
  type MouseEvent,
  type TaggedMouseEvent,
} from "./mouse.js";
import { ProxyInspector } from "./ProxyInspector.js";
import { RenameDialog } from "./RenameDialog.js";
import { SettingsDialog, type SettingsTab } from "./SettingsDialog.js";
import { WorkspaceDialog } from "./WorkspaceDialog.js";
import {
  activeStatusEntry,
  createStatusLog,
  expireStatusMessages,
  markAllMessagesRead,
  onStatusKeyPressed,
  pushStatusMessage,
  unreadErrorCount,
  type StatusLogState,
} from "./statusLog.js";
import {
  IconContext,
  ThemeContext,
  formatCtx,
  getTheme,
  iconGlyph,
  truncateText,
  type IconStyle,
  type ThemeId,
} from "./theme.js";
import { AppStatusBar, ConfirmDialog, computeStatusBarLayout } from "./ui.js";

export type Route =
  | { page: "home" }
  | { page: "agent"; sessionId?: string }
  | { page: "proxy" }
  | { page: "eval" };

type ModalKind =
  | "palette"
  | "models"
  | "settings"
  | "workspace"
  | "messages"
  | "trace_detail"
  | "rename"
  | "stop_confirm"
  | "delete_confirm"
  | "quit_confirm"
  | null;

const PAGE_CYCLE: Array<"home" | "proxy" | "eval"> = ["home", "proxy", "eval"];

export interface SessionAgentState {
  sessionId?: string;
  title?: string;
  workspaceRoot?: string;
  contextDirs?: ContextDir[];
  activeRunId?: string | null;
  activeStartedAtMs?: number;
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
  defaultContextDirs?: ContextDir[];
  pendingApproval?: ApprovalRequest | null;
  pendingApprovals?: ApprovalRequest[];
  budgetSummary?: string;
  compactedCount?: number;
  traces?: ProxyTrace[];
  selectedTraceDetail?: ProxyTraceDetail | null;
  evalRuns?: EvalRunSummary[];
  activeEvalDetail?: EvalRunDetail | null;
  statusMessage?: string;
  statusMessageSeverity?: "info" | "error";
  statusMessageKind?: "reply" | "news";
  statusMessageSeq?: number;
  socketPath: string;
  initialRoute?: Route;
  forcedRoute?: { seq: number; route: Route } | null;
  initialTheme?: ThemeId;
  initialIconStyle?: IconStyle;
  initialGraphicsMode?: GraphicsMode;
  initialTranscriptMode?: TranscriptViewMode;
  initialSampling?: ModelSamplingPrefs;
  daemonConfig?: ConfigResponse | null;
  mcpProbes?: Record<string, MCPProbeResult>;
  jetbrainsCandidates?: JetBrainsCandidate[];
  jetbrainsDiscovering?: boolean;
  graphicsSupported?: boolean;
  graphicsReason?: string;
  mouseEnabled?: boolean;
  sessionStates?: Record<string, SessionAgentState>;
  homeLoading?: boolean;
  homeReloading?: boolean;
  homeLoadError?: string;
  onRouteChange?: (route: Route) => void;
  onOpenSession?: (sessionId: string) => void;
  onForkSession?: (sessionId: string) => void;
  onStopSession?: (session: Session) => void;
  onRenameSession?: (sessionId: string | undefined, title: string, autoGenerate: boolean) => void;
  onDeleteSession?: (session: Session) => void;
  onCopyText?: (text: string, label: string) => void;
  onReadClipboard?: () => Promise<string | null>;
  onRefreshSessions?: () => void;
  onSavePreferences?: (
    theme: ThemeId,
    iconStyle: IconStyle,
    graphicsMode: GraphicsMode,
    sampling?: ModelSamplingPrefs,
    transcriptMode?: TranscriptViewMode,
  ) => void;
  onChangeTranscriptMode?: (mode: TranscriptViewMode) => void;
  onCompactSession?: (sessionId: string | undefined, instructions: string) => void;
  onExportSession?: (sessionId: string | undefined, outputPath: string) => void;
  onUpdateSampling?: (next: ModelSamplingPrefs) => void;
  onRefreshConfig?: () => void;
  onSaveDaemonConfig?: (patch: UpdateConfigRequest) => void;
  onUpsertMCPServer?: (spec: MCPServerSpec) => void;
  onDeleteMCPServer?: (name: string) => void;
  onTestMCPServer?: (name: string) => void;
  onDiscoverJetBrains?: () => void;
  onConnectJetBrains?: (candidate?: JetBrainsCandidate) => void;
  onUpdateWorkspace?: (sessionId: string | undefined, nextPath: string) => void;
  onUpdateContextDirs?: (sessionId: string | undefined, nextDirs: ContextDir[]) => void;
  onUpdateGlobalDirs?: (nextDirs: ContextDir[]) => void;
  onSubmitPrompt?: (prompt: string, sessionId?: string) => void;
  onSteerRun?: (message: string, mode: "inject" | "interrupt", sessionId?: string) => void;
  onPopQueued?: (sessionId?: string) => QueuedRunView | string | void;
  onClearQueue?: (sessionId?: string) => void;
  onCyclePolicyProfile?: (sessionId?: string) => void;
  onCancelRun?: (sessionId?: string) => void;
  onSelectModel?: (modelId: string, sessionId?: string) => void;
  onRefreshModels?: () => void;
  onNewSession?: () => void;
  onClearTurns?: (sessionId?: string) => void;
  onDecideApproval?: (
    approvalId: string,
    decision: "approve_once" | "approve_session" | "deny",
    sessionId?: string,
  ) => void;
  onSelectTrace?: (traceId: string) => void;
  onSaveCassette?: (traceId: string) => void;
  onReplayTrace?: (trace: ProxyTrace) => void;
  onRunEval?: (suiteName: string, mode: "replay" | "live") => void;
  onExportEval?: (evalRunId: string) => void;
}

const PROFILE_ORDER: PolicyProfile[] = ["default-strict", "auto-edit", "plan-readonly"];

const GLOBAL_HELP: Array<[string, string]> = [
  ["Alt+[ / Alt+]", "Instances / Active chat"],
  ["Alt+J", "Jump to waiting approval"],
  ["Ctrl+K", "Approve pending action"],
  ["Alt+P", "Command palette"],
  ["Ctrl+M", "Select model"],
  ["Ctrl+N", "New instance"],
  ["Ctrl+L", "Refresh screen"],
  ["Ctrl+C x2", "Detach (keeps daemon)"],
  ["Alt+H / ? / /help", "Help shortcuts & mouse"],
  ["Alt+C / Ctrl+Y", "Copy last reply"],
  ["Ctrl+V / Shift+Drag", "Paste / select text"],
  ["Click / Drag / Wheel", "Nav, scrollbar, scroll"],
];

function routeKey(r: Route): string {
  return r.page === "agent" ? r.sessionId ?? "__draft__" : "";
}

function dedupContextDirsCount(sessionDirs: ContextDir[], globalDirs: ContextDir[]): number {
  const seen = new Set<string>();
  for (const d of globalDirs) {
    if (d.path) seen.add(d.path);
  }
  for (const d of sessionDirs) {
    if (d.path) seen.add(d.path);
  }
  return seen.size;
}

function resolveCliDirPath(raw: string, baseDir: string): { path?: string; error?: string } {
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
  return { path: clean };
}

function parseDirAndMode(
  raw: string,
  baseDir: string,
): { path?: string; mode?: "rw" | "ro"; error?: string } {
  const parts = raw.trim().split(/\s+/).filter(Boolean);
  if (parts.length === 0) return { error: "Directory path cannot be empty" };
  let mode: "rw" | "ro" = "rw";
  let rawPath = parts.join(" ");
  if (parts.length >= 2) {
    const tail = parts[parts.length - 1]!.toLowerCase();
    if (tail === "ro" || tail === "rw") {
      mode = tail;
      rawPath = parts.slice(0, -1).join(" ");
    }
  }
  if (rawPath.endsWith(":ro")) {
    mode = "ro";
    rawPath = rawPath.slice(0, -3);
  } else if (rawPath.endsWith(":rw")) {
    mode = "rw";
    rawPath = rawPath.slice(0, -3);
  }
  const resolved = resolveCliDirPath(rawPath, baseDir);
  if (resolved.error || !resolved.path) return { error: resolved.error };
  return { path: resolved.path, mode };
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
  defaultContextDirs = [],
  pendingApproval = null,
  pendingApprovals = [],
  budgetSummary = "",
  compactedCount = 0,
  traces = [],
  selectedTraceDetail = null,
  evalRuns = [],
  activeEvalDetail = null,
  statusMessage = "",
  statusMessageSeverity,
  statusMessageKind,
  statusMessageSeq = 0,
  initialRoute = { page: "home" },
  forcedRoute = null,
  initialTheme = "solar-forge",
  initialIconStyle = "plain",
  initialGraphicsMode = "auto",
  initialTranscriptMode = "compact",
  initialSampling,
  daemonConfig = null,
  mcpProbes = {},
  jetbrainsCandidates = [],
  jetbrainsDiscovering = false,
  graphicsSupported = false,
  graphicsReason = "",
  mouseEnabled = true,
  sessionStates,
  homeLoading = false,
  homeReloading = false,
  homeLoadError = "",
  onRouteChange,
  onOpenSession,
  onForkSession,
  onStopSession,
  onRenameSession,
  onDeleteSession,
  onCopyText,
  onReadClipboard,
  onRefreshSessions,
  onSavePreferences,
  onChangeTranscriptMode,
  onCompactSession,
  onExportSession,
  onUpdateSampling,
  onRefreshConfig,
  onSaveDaemonConfig,
  onUpsertMCPServer,
  onDeleteMCPServer,
  onTestMCPServer,
  onDiscoverJetBrains,
  onConnectJetBrains,
  onUpdateWorkspace,
  onUpdateContextDirs,
  onUpdateGlobalDirs,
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
  const [route, setRoute] = useState<Route>(initialRoute);
  const lastForcedRouteSeqRef = useRef<number>(-1);
  const [lastAgentSessionId, setLastAgentSessionId] = useState<string | undefined>(
    initialRoute.page === "agent" ? initialRoute.sessionId : undefined,
  );
  const [themeId, setThemeId] = useState<ThemeId>(initialTheme);
  const [iconStyle, setIconStyle] = useState<IconStyle>(initialIconStyle);
  const [graphicsMode, setGraphicsMode] = useState<GraphicsMode>(initialGraphicsMode);
  const [transcriptMode, setTranscriptMode] = useState<TranscriptViewMode>(initialTranscriptMode);
  const [displayFlags, setDisplayFlags] = useState<{ showThinking: boolean; toolVerbose: boolean }>(() => ({
    showThinking: initialTranscriptMode === "expanded",
    toolVerbose: initialTranscriptMode === "expanded",
  }));
  const [thoughtsToggleSignal, setThoughtsToggleSignal] = useState(0);
  const [sampling, setSampling] = useState<ModelSamplingPrefs>(() => ({
    ...DEFAULT_SAMPLING_PREFS,
    ...(initialSampling ?? {}),
  }));
  const [settingsTab, setSettingsTab] = useState<SettingsTab>("appearance");
  const graphicsEnabled =
    graphicsMode === "on" || (graphicsMode === "auto" && graphicsSupported);
  const [localProfile, setLocalProfile] = useState<PolicyProfile>(policyProfile);
  const [modal, setModal] = useState<ModalKind>(null);
  const [helpOpen, setHelpOpen] = useState(false);
  const [stopTarget, setStopTarget] = useState<Session | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<Session | null>(null);
  const [renameTarget, setRenameTarget] = useState<{ sessionId?: string; currentTitle: string } | null>(null);
  const [workspaceTarget, setWorkspaceTarget] = useState<{ sessionId?: string } | null>(null);
  const [clearDraftSignal, setClearDraftSignal] = useState(0);
  const [statusLog, setStatusLog] = useState<StatusLogState>(createStatusLog);
  const [homeFiltering, setHomeFiltering] = useState(false);
  const [proxyFiltering, setProxyFiltering] = useState(false);
  const [proxySelectedTraceId, setProxySelectedTraceId] = useState<string | null>(null);
  const [inspectedTrace, setInspectedTrace] = useState<ProxyTrace | null>(null);
  const [mouseEvent, setMouseEvent] = useState<TaggedMouseEvent | null>(null);
  const mouseSeqRef = useRef(1);
  const mouseQueueRef = useRef<Array<{ seq: number; event: MouseEvent }>>([]);
  const lastCtrlCRef = useRef(0);
  const lastExtMsgRef = useRef<{ seq: number; text: string }>({ seq: -1, text: "" });

  const composerStateRef = useRef<ComposerState>({
    typing: initialRoute.page === "agent" && !pendingApproval,
    slashCompleting: false,
    hasDraft: false,
  });
  const [composerTyping, setComposerTyping] = useState(initialRoute.page === "agent" && !pendingApproval);
  const slashTabConsumedRef = useRef(false);

  const { exit } = useApp();
  const { stdout } = useStdout();
  const { termWidth, termHeight, contentWidth, bodyHeight } = useTerminalSize();
  const railCol = Math.floor((termWidth - contentWidth) / 2) + contentWidth;
  const th = getTheme(themeId);

  const addMessage = useCallback(
    (kind: "reply" | "news", severity: "info" | "error", text: string) => {
      if (!text.trim()) return;
      setStatusLog((prev) => pushStatusMessage(prev, kind, severity, text).state);
    },
    [],
  );

  useEffect(() => {
    if (!statusMessage) return;
    if (statusMessageSeq === lastExtMsgRef.current.seq && statusMessage === lastExtMsgRef.current.text) {
      return;
    }
    lastExtMsgRef.current = { seq: statusMessageSeq, text: statusMessage };
    const inferredErr =
      statusMessageSeverity === "error" || /fail|error|exceeded/i.test(statusMessage);
    const kind = statusMessageKind ?? (inferredErr ? "news" : "reply");
    addMessage(kind, inferredErr ? "error" : "info", statusMessage);
  }, [statusMessage, statusMessageSeq, statusMessageSeverity, statusMessageKind, addMessage]);

  useEffect(() => {
    const timer = setInterval(() => {
      setStatusLog((prev) => expireStatusMessages(prev));
    }, 500);
    return () => clearInterval(timer);
  }, []);

  useEffect(() => {
    setLocalProfile(policyProfile);
  }, [policyProfile]);

  useEffect(() => {
    onRouteChange?.(route);
    if (route.page === "agent") {
      setLastAgentSessionId(route.sessionId);
    }
  }, [route, onRouteChange]);

  const navigate = useCallback((next: Route) => {
    setModal(null);
    setHelpOpen(false);
    setRoute(next);
    if (next.page === "agent") {
      setComposerTyping(true);
    } else {
      setComposerTyping(false);
      composerStateRef.current = { typing: false, slashCompleting: false, hasDraft: false };
    }
  }, []);

  useEffect(() => {
    if (forcedRoute && forcedRoute.seq !== lastForcedRouteSeqRef.current) {
      lastForcedRouteSeqRef.current = forcedRoute.seq;
      navigate(forcedRoute.route);
    }
  }, [forcedRoute, navigate]);

  const stepPage = useCallback(
    (delta: -1 | 1) => {
      const idx = PAGE_CYCLE.indexOf(route.page === "agent" ? "home" : route.page);
      const nextPage = PAGE_CYCLE[(idx + delta + PAGE_CYCLE.length) % PAGE_CYCLE.length]!;
      navigate({ page: nextPage });
    },
    [route.page, navigate],
  );

  const openSession = useCallback(
    (sessionId: string) => {
      onOpenSession?.(sessionId);
      navigate({ page: "agent", sessionId });
    },
    [onOpenSession, navigate],
  );

  const openNewInstance = useCallback(() => {
    onNewSession?.();
    navigate({ page: "agent", sessionId: undefined });
  }, [onNewSession, navigate]);

  const openMessages = useCallback(() => {
    setStatusLog((prev) => markAllMessagesRead(prev));
    setModal("messages");
  }, []);

  const handleComposerStateChange = useCallback((st: ComposerState) => {
    composerStateRef.current = st;
    setComposerTyping(st.typing);
  }, []);

  const allPendingApprovals = useMemo(() => {
    const out = [...pendingApprovals];
    if (pendingApproval && !out.some((a) => a.approval_id === pendingApproval.approval_id)) {
      out.push(pendingApproval);
    }
    if (sessionStates) {
      for (const st of Object.values(sessionStates)) {
        if (st.pendingApproval && !out.some((a) => a.approval_id === st.pendingApproval!.approval_id)) {
          out.push(st.pendingApproval);
        }
      }
    }
    return out;
  }, [pendingApprovals, pendingApproval, sessionStates]);

  const currentAgentState =
    route.page === "agent" ? sessionStates?.[routeKey(route)] : undefined;
  const effectiveApproval = currentAgentState ? currentAgentState.pendingApproval : pendingApproval;
  const effectiveStatus = currentAgentState ? currentAgentState.activeStatus : activeStatus;
  const effectiveProfile = currentAgentState ? currentAgentState.policyProfile : localProfile;
  const effectiveModel = currentAgentState?.modelOverride ?? activeModel;
  const effectiveSession =
    route.page === "agent" && route.sessionId
      ? sessions.find((s) => s.session_id === route.sessionId)
      : undefined;
  const activeTitle = currentAgentState?.title || effectiveSession?.title || effectiveSession?.last_prompt || "";

  const handleQuickDecideApproval = useCallback(
    (ses: Session, decision: "approve_once" | "deny") => {
      const ap = allPendingApprovals.find((a) => a.session_id === ses.session_id);
      if (!ap || !onDecideApproval) {
        addMessage("reply", "error", "Open instance to answer approval");
        return;
      }
      onDecideApproval(ap.approval_id, decision, ses.session_id);
    },
    [allPendingApprovals, onDecideApproval, addMessage],
  );

  // Header nav hit-zones (row 1, 1-based inclusive columns)
  const brandLabel = `${iconGlyph("brand", iconStyle)}AI-d`;
  const instLabel = "Instances";
  const proxyLabel = traces.length > 0 ? `Proxy (${traces.length})` : "Proxy";
  const evalLabel = "Evals";
  const navZones = useMemo(() => {
    let col = 2 + brandLabel.length + 2; // paddingX=1 (col 1 blank) + brand + gap=2
    const instStart = col;
    const instEnd = col + instLabel.length - 1;
    col = instEnd + 3; // gap=2
    const proxyStart = col;
    const proxyEnd = col + proxyLabel.length - 1;
    col = proxyEnd + 3;
    const evalStart = col;
    const evalEnd = col + evalLabel.length - 1;
    return {
      home: [instStart, instEnd] as [number, number],
      proxy: [proxyStart, proxyEnd] as [number, number],
      eval: [evalStart, evalEnd] as [number, number],
    };
  }, [brandLabel, proxyLabel]);

  const unreadErrors = unreadErrorCount(statusLog);
  const statusZones = useMemo(
    () => computeStatusBarLayout(termWidth, unreadErrors, th.name).zones,
    [termWidth, unreadErrors, th.name],
  );

  const handleMouseEvent = useCallback(
    (ev: MouseEvent) => {
      if (ev.kind === "press" && ev.button === "left") {
        // Top nav bar clicks (row 1)
        if (ev.row === 1 && modal === null && !helpOpen) {
          if (ev.col >= navZones.home[0] && ev.col <= navZones.home[1]) {
            navigate({ page: "home" });
            return;
          }
          if (route.page !== "agent") {
            if (ev.col >= navZones.proxy[0] && ev.col <= navZones.proxy[1]) {
              navigate({ page: "proxy" });
              return;
            }
            if (ev.col >= navZones.eval[0] && ev.col <= navZones.eval[1]) {
              navigate({ page: "eval" });
              return;
            }
          }
        }
        // Bottom status bar clicks (row termHeight)
        if (ev.row === termHeight) {
          if (statusZones.help && ev.col >= statusZones.help[0] && ev.col <= statusZones.help[1]) {
            setHelpOpen(true);
            return;
          }
          if (statusZones.theme && ev.col >= statusZones.theme[0] && ev.col <= statusZones.theme[1]) {
            setModal("settings");
            return;
          }
          if (statusZones.warn && ev.col >= statusZones.warn[0] && ev.col <= statusZones.warn[1]) {
            openMessages();
            return;
          }
        }
      }
      const item = { seq: mouseSeqRef.current++, event: ev };
      mouseQueueRef.current.push(item);
      if (mouseQueueRef.current.length > 64) {
        mouseQueueRef.current.splice(0, mouseQueueRef.current.length - 64);
      }
      setMouseEvent({
        seq: item.seq,
        event: item.event,
        batch: mouseQueueRef.current.slice(),
      });
    },
    [modal, helpOpen, navZones, route.page, navigate, termHeight, statusZones, openMessages],
  );

  useMouseTracking({ enabled: mouseEnabled, onEvent: handleMouseEvent });

  const availableCommands: PaletteCommand[] = useMemo(() => {
    const cmds: PaletteCommand[] = [
      { id: "go_home", label: "Go to Instances", keys: "Alt+[" },
      { id: "go_agent", label: "Go to Active instance", keys: "Alt+]" },
      { id: "go_proxy", label: "Go to Proxy", keys: "/proxy" },
      { id: "go_eval", label: "Go to Evals", keys: "/eval" },
      { id: "new_instance", label: "New instance", keys: "Ctrl+N" },
      { id: "select_model", label: "Select model", keys: "Ctrl+M" },
      { id: "open_messages", label: "Messages", keys: "/messages" },
      { id: "open_settings", label: "Settings", keys: "/config" },
      { id: "workspace_dirs", label: "Workspace & context dirs", keys: "/dirs" },
      { id: "manage_mcp", label: "MCP servers & JetBrains", keys: "/mcp" },
      { id: "connect_jetbrains", label: "Connect JetBrains IDE", keys: "/jetbrains" },
      { id: "daemon_config", label: "Daemon config", keys: "/config daemon" },
    ];
    if (route.page === "home") {
      cmds.push({ id: "refresh_sessions", label: "Refresh instances", keys: "r" });
    }
    if (route.page === "agent") {
      cmds.push({
        id: "toggle_view_mode",
        label: transcriptMode === "expanded" ? "Condense thoughts & turns" : "Expand thoughts & turns",
        keys: "Ctrl+O / /view",
      });
      cmds.push({ id: "compact_context", label: "Compact context", keys: "/compact" });
      cmds.push({ id: "export_session", label: "Export session JSON", keys: "/export" });
      cmds.push({ id: "tune_params", label: "Model & context settings", keys: "/params" });
      cmds.push({ id: "rename_instance", label: "Rename instance", keys: "/rename" });
      cmds.push({ id: "copy_last", label: "Copy last reply", keys: "Alt+C / /copy" });
      cmds.push({ id: "clear_transcript", label: "Clear transcript", keys: "/clear" });
      cmds.push({ id: "cycle_mode", label: "Cycle autonomy mode", keys: "Shift+Tab" });
      if (effectiveStatus === "running") {
        cmds.push({ id: "stop_run", label: "Stop active run", keys: "Esc" });
      }
      if ((currentAgentState?.queuedRuns ?? queuedRuns).length > 0) {
        cmds.push({ id: "clear_queue", label: "Clear queued runs", keys: "/clearqueue" });
      }
    } else if (sessions.length > 0 && route.page === "home") {
      cmds.push({ id: "rename_instance", label: "Rename selected instance", keys: "R" });
    }
    cmds.push({ id: "open_help", label: "Help shortcuts & mouse", keys: "Alt+H / /help" });
    cmds.push({ id: "quit", label: "Detach AI-d", keys: "Ctrl+C x2" });
    return cmds;
  }, [route.page, effectiveStatus, currentAgentState?.queuedRuns, queuedRuns, sessions.length, transcriptMode]);

  const handleCopy = useCallback(
    (target: "last" | "code" | "all" | "draft", draftText = "") => {
      const activeTurns = currentAgentState ? currentAgentState.turns : turns;
      const streaming = currentAgentState ? currentAgentState.activeText : activeText;
      let payload = "";
      let label = "reply";
      if (target === "draft") {
        payload = draftText;
        label = "draft";
      } else if (target === "all") {
        payload = formatTranscriptForCopy(activeTurns, streaming);
        label = "transcript";
      } else if (target === "code") {
        let code = streaming ? extractLastCodeBlock(streaming) : null;
        if (!code) {
          for (let i = activeTurns.length - 1; i >= 0; i--) {
            const t = activeTurns[i]!;
            if (t.role === "assistant") {
              code = extractLastCodeBlock(t.text);
              if (code) break;
            }
          }
        }
        if (!code) {
          addMessage("reply", "info", "No code block found to copy");
          return;
        }
        payload = code;
        label = "code block";
      } else {
        if (streaming.trim()) {
          payload = streaming.trim();
        } else {
          for (let i = activeTurns.length - 1; i >= 0; i--) {
            const t = activeTurns[i]!;
            if (t.role === "assistant" && t.text.trim()) {
              payload = t.text.trim();
              break;
            }
          }
        }
      }
      if (!payload) {
        addMessage("reply", "info", `Nothing in ${label} to copy`);
        return;
      }
      if (onCopyText) {
        onCopyText(payload, label);
        addMessage("reply", "info", `Copied ${label} (${payload.length} chars)`);
        return;
      }
      writeClipboard(payload, stdout)
        .then((res) => {
          if (res.ok) addMessage("reply", "info", `Copied ${label} (${payload.length} chars)`);
          else addMessage("reply", "error", "Clipboard unavailable");
        })
        .catch(() => addMessage("reply", "error", "Clipboard write failed"));
    },
    [currentAgentState, turns, activeText, onCopyText, stdout, addMessage],
  );

  const runPaletteCommand = useCallback(
    (id: string) => {
      switch (id) {
        case "go_home":
          navigate({ page: "home" });
          break;
        case "go_agent":
          navigate({ page: "agent", sessionId: lastAgentSessionId });
          break;
        case "go_proxy":
          navigate({ page: "proxy" });
          break;
        case "go_eval":
          navigate({ page: "eval" });
          break;
        case "new_instance":
          openNewInstance();
          break;
        case "rename_instance": {
          const sid = route.page === "agent" ? route.sessionId : sessions[0]?.session_id;
          const title = route.page === "agent" ? activeTitle : (sessions[0]?.title || "");
          setRenameTarget({ sessionId: sid, currentTitle: title });
          setModal("rename");
          break;
        }
        case "copy_last":
          handleCopy("last");
          break;
        case "select_model":
          onRefreshModels?.();
          setModal("models");
          break;
        case "open_messages":
          openMessages();
          break;
        case "open_settings":
          onRefreshConfig?.();
          setSettingsTab("appearance");
          setModal("settings");
          break;
        case "workspace_dirs":
          setWorkspaceTarget({ sessionId: route.page === "agent" ? route.sessionId : undefined });
          setModal("workspace");
          break;
        case "manage_mcp":
          onRefreshConfig?.();
          onDiscoverJetBrains?.();
          setSettingsTab("mcp");
          setModal("settings");
          break;
        case "connect_jetbrains":
          onRefreshConfig?.();
          onDiscoverJetBrains?.();
          setSettingsTab("mcp");
          setModal("settings");
          break;
        case "daemon_config":
          onRefreshConfig?.();
          setSettingsTab("daemon");
          setModal("settings");
          break;
        case "tune_params":
          setSettingsTab("model");
          setModal("settings");
          break;
        case "toggle_view_mode": {
          const nextMode: TranscriptViewMode = transcriptMode === "expanded" ? "compact" : "expanded";
          setTranscriptMode(nextMode);
          setDisplayFlags({ showThinking: nextMode === "expanded", toolVerbose: nextMode === "expanded" });
          onChangeTranscriptMode?.(nextMode);
          addMessage("reply", "info", nextMode === "expanded" ? "View: expanded (full thoughts & turns)" : "View: compact (folded thoughts & turns)");
          break;
        }
        case "compact_context":
          if (onCompactSession) onCompactSession(route.page === "agent" ? route.sessionId : undefined, "");
          else addMessage("reply", "info", "Compacting context");
          break;
        case "export_session":
          if (onExportSession) onExportSession(route.page === "agent" ? route.sessionId : undefined, "");
          else addMessage("reply", "info", "Export session unavailable");
          break;
        case "refresh_sessions":
          onRefreshSessions?.();
          addMessage("reply", "info", "Refreshed instances");
          break;
        case "clear_transcript":
          onClearTurns?.(route.page === "agent" ? route.sessionId : undefined);
          break;
        case "cycle_mode":
          if (onCyclePolicyProfile) onCyclePolicyProfile(route.page === "agent" ? route.sessionId : undefined);
          else {
            setLocalProfile((p) => {
              const next = PROFILE_ORDER[(PROFILE_ORDER.indexOf(p) + 1) % PROFILE_ORDER.length]!;
              addMessage("reply", "info", `Autonomy mode: ${next}`);
              return next;
            });
          }
          break;
        case "stop_run":
          onCancelRun?.(route.page === "agent" ? route.sessionId : undefined);
          break;
        case "clear_queue":
          onClearQueue?.(route.page === "agent" ? route.sessionId : undefined);
          break;
        case "open_help":
          setHelpOpen(true);
          break;
        case "quit":
          if (composerStateRef.current.hasDraft) setModal("quit_confirm");
          else exit();
          break;
      }
    },
    [
      addMessage,
      exit,
      lastAgentSessionId,
      navigate,
      onCancelRun,
      onChangeTranscriptMode,
      onClearQueue,
      onClearTurns,
      onCompactSession,
      onExportSession,
      onCyclePolicyProfile,
      onDiscoverJetBrains,
      onRefreshConfig,
      onRefreshModels,
      onRefreshSessions,
      openMessages,
      openNewInstance,
      route,
      sessions,
      activeTitle,
      handleCopy,
      transcriptMode,
    ],
  );

  const applySamplingUpdate = useCallback(
    (next: ModelSamplingPrefs, note: string) => {
      setSampling(next);
      onUpdateSampling?.(next);
      addMessage("reply", "info", note);
    },
    [onUpdateSampling, addMessage],
  );

  const handleSlashOrPrompt = useCallback(
    (prompt: string, sessionId?: string) => {
      const trimmed = prompt.trim();
      const lower = trimmed.toLowerCase();
      if (lower === "/models") {
        onRefreshModels?.();
        setModal("models");
        return;
      }
      if (lower === "/help") {
        setHelpOpen(true);
        return;
      }
      if (lower === "/compact" || lower.startsWith("/compact ")) {
        const focus = trimmed.slice(8).trim();
        if (onCompactSession) {
          onCompactSession(sessionId, focus);
        } else {
          addMessage("reply", "info", focus ? `Compacting context (${focus})` : "Compacting context");
        }
        return;
      }
      if (lower === "/export" || lower.startsWith("/export ")) {
        const targetPath = trimmed.slice(7).trim();
        if (onExportSession) {
          onExportSession(sessionId, targetPath);
        } else {
          addMessage("reply", "info", "Export session unavailable");
        }
        return;
      }
      if (lower === "/autocompact" || lower.startsWith("/autocompact ")) {
        const arg = lower.slice(12).trim();
        if (!arg) {
          addMessage(
            "reply",
            "info",
            sampling.autoCompact
              ? `Auto-compact: ON at ${Math.round(sampling.compactThreshold * 100)}%`
              : "Auto-compact: OFF",
          );
          return;
        }
        if (arg === "on" || arg === "true") {
          const next = { ...sampling, autoCompact: true };
          applySamplingUpdate(next, `Auto-compact: ON at ${Math.round(next.compactThreshold * 100)}%`);
          return;
        }
        if (arg === "off" || arg === "false") {
          applySamplingUpdate({ ...sampling, autoCompact: false }, "Auto-compact: OFF");
          return;
        }
        const pctRaw = arg.endsWith("%") ? Number(arg.slice(0, -1)) : Number(arg);
        if (!Number.isFinite(pctRaw)) {
          addMessage("reply", "error", "Usage: /autocompact on | off | 30%-95%");
          return;
        }
        const ratio = pctRaw > 1 ? pctRaw / 100 : pctRaw;
        if (ratio < 0.3 || ratio > 0.95) {
          addMessage("reply", "error", "Compact threshold must be between 30% and 95%");
          return;
        }
        const rounded = Number(ratio.toFixed(2));
        applySamplingUpdate(
          { ...sampling, autoCompact: true, compactThreshold: rounded },
          `Auto-compact: ON at ${Math.round(rounded * 100)}%`,
        );
        return;
      }
      if (lower === "/params" || lower === "/sampling") {
        setSettingsTab("model");
        setModal("settings");
        return;
      }
      if (lower === "/expand") {
        setTranscriptMode("expanded");
        setDisplayFlags({ showThinking: true, toolVerbose: true });
        onChangeTranscriptMode?.("expanded");
        addMessage("reply", "info", "View: expanded (full thoughts & turns)");
        return;
      }
      if (lower === "/collapse") {
        setTranscriptMode("compact");
        setDisplayFlags({ showThinking: false, toolVerbose: false });
        onChangeTranscriptMode?.("compact");
        addMessage("reply", "info", "View: compact (folded thoughts & turns)");
        return;
      }
      if (lower === "/view" || lower.startsWith("/view ")) {
        const arg = lower.slice(5).trim();
        let nextMode: TranscriptViewMode | null = null;
        if (!arg) nextMode = transcriptMode === "expanded" ? "compact" : "expanded";
        else if (arg === "expanded" || arg === "full") nextMode = "expanded";
        else if (arg === "compact" || arg === "collapsed") nextMode = "compact";
        if (!nextMode) {
          addMessage("reply", "error", "Usage: /view [compact | expanded]");
          return;
        }
        setTranscriptMode(nextMode);
        setDisplayFlags({ showThinking: nextMode === "expanded", toolVerbose: nextMode === "expanded" });
        onChangeTranscriptMode?.(nextMode);
        addMessage(
          "reply",
          "info",
          nextMode === "expanded"
            ? "View: expanded (full thoughts & turns)"
            : "View: compact (folded thoughts & turns)",
        );
        return;
      }
      if (lower === "/thoughts") {
        setThoughtsToggleSignal((n) => n + 1);
        addMessage("reply", "info", "Toggled model thoughts");
        return;
      }
      const getTargetWS = (): string => {
        if (sessionId) {
          return (
            sessionStates?.[sessionId]?.workspaceRoot ??
            sessions.find((s) => s.session_id === sessionId)?.workspace_root ??
            workspaceRoot
          );
        }
        return sessionStates?.["__draft__"]?.workspaceRoot ?? workspaceRoot;
      };
      const getTargetDirs = (): ContextDir[] => {
        if (sessionId) {
          return (
            sessionStates?.[sessionId]?.contextDirs ??
            sessions.find((s) => s.session_id === sessionId)?.context_dirs ??
            []
          );
        }
        return sessionStates?.["__draft__"]?.contextDirs ?? defaultContextDirs;
      };
      const applyAddDir = (arg: string) => {
        const parsed = parseDirAndMode(arg, getTargetWS());
        if (parsed.error || !parsed.path || !parsed.mode) {
          addMessage("reply", "error", parsed.error ?? "Usage: /add-dir <path> [ro|rw]");
          return;
        }
        const cur = getTargetDirs();
        const next = [...cur];
        const idx = next.findIndex((d) => d.path === parsed.path);
        const entry: ContextDir = { path: parsed.path, mode: parsed.mode };
        if (idx >= 0) next[idx] = entry;
        else next.push(entry);
        if (onUpdateContextDirs) onUpdateContextDirs(sessionId, next);
        else addMessage("reply", "info", `Added ${shortenHome(parsed.path)} [${parsed.mode}]`);
      };
      const applyRemoveDir = (arg: string) => {
        const rawArg = arg.trim();
        if (!rawArg) {
          addMessage("reply", "error", "Usage: /rm-dir <path>");
          return;
        }
        const resolved = resolveCliDirPath(rawArg, getTargetWS()).path ?? rawArg;
        const cur = getTargetDirs();
        const next = cur.filter(
          (d) => d.path !== rawArg && d.path !== resolved && shortenHome(d.path) !== rawArg,
        );
        if (next.length === cur.length) {
          addMessage("reply", "error", `Directory not in session context: ${rawArg}`);
          return;
        }
        if (onUpdateContextDirs) onUpdateContextDirs(sessionId, next);
        else addMessage("reply", "info", `Removed ${rawArg}`);
      };
      if (lower === "/dirs") {
        setWorkspaceTarget({ sessionId });
        setModal("workspace");
        return;
      }
      if (lower === "/context" || lower.startsWith("/context ")) {
        const rest = trimmed.slice(8).trim();
        if (!rest) {
          setWorkspaceTarget({ sessionId });
          setModal("workspace");
          return;
        }
        const sp = rest.indexOf(" ");
        const sub = (sp >= 0 ? rest.slice(0, sp) : rest).toLowerCase();
        const arg = sp >= 0 ? rest.slice(sp + 1).trim() : "";
        if (sub === "add") {
          applyAddDir(arg);
          return;
        }
        if (sub === "rm" || sub === "remove" || sub === "del" || sub === "delete") {
          applyRemoveDir(arg);
          return;
        }
        addMessage("reply", "error", "Usage: /context [add <path> [ro|rw] | rm <path>]");
        return;
      }
      if (lower === "/add-dir" || lower.startsWith("/add-dir ")) {
        const arg = trimmed.slice(8).trim();
        if (!arg) {
          setWorkspaceTarget({ sessionId });
          setModal("workspace");
          return;
        }
        applyAddDir(arg);
        return;
      }
      if (lower === "/rm-dir" || lower.startsWith("/rm-dir ")) {
        applyRemoveDir(trimmed.slice(7));
        return;
      }
      if (lower === "/workspace" || lower === "/cd" || lower.startsWith("/workspace ") || lower.startsWith("/cd ")) {
        const prefixLen = lower.startsWith("/workspace") ? 10 : 3;
        const arg = trimmed.slice(prefixLen).trim();
        if (!arg) {
          setWorkspaceTarget({ sessionId });
          setModal("workspace");
          return;
        }
        const res = resolveCliDirPath(arg, getTargetWS());
        if (res.error || !res.path) {
          addMessage("reply", "error", res.error ?? "Invalid workspace path");
          return;
        }
        if (onUpdateWorkspace) onUpdateWorkspace(sessionId, res.path);
        else addMessage("reply", "info", `Workspace set to ${shortenHome(res.path)}`);
        return;
      }
      if (lower === "/mcp" || lower.startsWith("/mcp ")) {
        const rest = trimmed.slice(4).trim();
        if (!rest) {
          onRefreshConfig?.();
          onDiscoverJetBrains?.();
          setSettingsTab("mcp");
          setModal("settings");
          return;
        }
        const parts = rest.split(/\s+/);
        const sub = parts[0]!.toLowerCase();
        if (sub === "add" && parts.length >= 3) {
          const name = parts[1]!;
          const target = parts[2]!;
          const isURL = target.startsWith("http://") || target.startsWith("https://");
          const spec: MCPServerSpec = isURL
            ? {
                name,
                enabled: true,
                transport: target.toLowerCase().endsWith("/sse") ? "sse" : "streamable_http",
                url: target,
                tool_policy: "ask_user",
              }
            : {
                name,
                enabled: true,
                transport: "stdio",
                command: target,
                args: parts.length > 3 ? parts.slice(3) : undefined,
                tool_policy: "ask_user",
              };
          if (onUpsertMCPServer) onUpsertMCPServer(spec);
          else addMessage("reply", "info", `Added MCP server ${name}`);
          return;
        }
        if (sub === "test" && parts.length >= 2) {
          if (onTestMCPServer) onTestMCPServer(parts[1]!);
          else addMessage("reply", "info", `Testing MCP server ${parts[1]!}`);
          return;
        }
        if ((sub === "rm" || sub === "remove" || sub === "delete") && parts.length >= 2) {
          if (onDeleteMCPServer) onDeleteMCPServer(parts[1]!);
          else addMessage("reply", "info", `Removed MCP server ${parts[1]!}`);
          return;
        }
        addMessage("reply", "error", "Usage: /mcp [add <name> <url|cmd...> | test <name> | rm <name>]");
        return;
      }
      if (lower === "/jetbrains" || lower === "/jb" || lower.startsWith("/jetbrains ") || lower.startsWith("/jb ")) {
        const prefixLen = lower.startsWith("/jetbrains") ? 10 : 3;
        const rest = trimmed.slice(prefixLen).trim();
        if (!rest) {
          onRefreshConfig?.();
          onDiscoverJetBrains?.();
          setSettingsTab("mcp");
          setModal("settings");
          return;
        }
        const parts = rest.split(/\s+/);
        if (parts[0]!.toLowerCase() === "connect") {
          const slug = parts[1]?.toLowerCase();
          const cand = slug
            ? jetbrainsCandidates.find((c) => c.ide.toLowerCase() === slug) ?? ({ ide: slug } as JetBrainsCandidate)
            : jetbrainsCandidates.find((c) => !c.already_configured) ?? jetbrainsCandidates[0];
          if (onConnectJetBrains) onConnectJetBrains(cand);
          else addMessage("reply", "info", `Connecting JetBrains (${slug || cand?.ide || "intellij"})`);
          return;
        }
        addMessage("reply", "error", "Usage: /jetbrains [connect [ide]]");
        return;
      }
      if (lower === "/set" || lower.startsWith("/set ")) {
        const parts = trimmed.slice(4).trim().split(/\s+/).filter(Boolean);
        if (parts.length < 2) {
          addMessage("reply", "error", "Usage: /set <temp|top_p|top_k|min_p|repeat|presence|frequency|max_tokens|seed|auto_compact|compact_threshold> <value|default>");
          return;
        }
        const key = parts[0]!.toLowerCase();
        const rawVal = parts[1]!.toLowerCase();
        const isReset = rawVal === "default" || rawVal === "reset" || rawVal === "unset" || rawVal === "clear";
        const numVal = Number(rawVal);
        const next: ModelSamplingPrefs = { ...sampling };
        const reject = (msg: string) => {
          addMessage("reply", "error", msg);
        };
        if (key === "temp" || key === "temperature") {
          if (isReset) delete next.temperature;
          else if (!Number.isFinite(numVal) || numVal < 0 || numVal > 2) return reject("temperature must be 0..2");
          else next.temperature = Number(numVal.toFixed(2));
        } else if (key === "top_p" || key === "topp") {
          if (isReset) delete next.topP;
          else if (!Number.isFinite(numVal) || numVal <= 0 || numVal > 1) return reject("top_p must be (0..1]");
          else next.topP = Number(numVal.toFixed(2));
        } else if (key === "top_k" || key === "topk") {
          if (isReset) delete next.topK;
          else if (!Number.isFinite(numVal) || !Number.isInteger(numVal) || numVal < 0) return reject("top_k must be integer >= 0");
          else next.topK = numVal;
        } else if (key === "min_p" || key === "minp") {
          if (isReset) delete next.minP;
          else if (!Number.isFinite(numVal) || numVal < 0 || numVal > 1) return reject("min_p must be 0..1");
          else next.minP = Number(numVal.toFixed(2));
        } else if (key === "repeat_penalty" || key === "repeat") {
          if (isReset) delete next.repeatPenalty;
          else if (!Number.isFinite(numVal) || numVal <= 0 || numVal > 5) return reject("repeat_penalty must be (0..5]");
          else next.repeatPenalty = Number(numVal.toFixed(2));
        } else if (key === "presence_penalty" || key === "presence") {
          if (isReset) delete next.presencePenalty;
          else if (!Number.isFinite(numVal) || numVal < -2 || numVal > 2) return reject("presence_penalty must be -2..2");
          else next.presencePenalty = Number(numVal.toFixed(2));
        } else if (key === "frequency_penalty" || key === "frequency") {
          if (isReset) delete next.frequencyPenalty;
          else if (!Number.isFinite(numVal) || numVal < -2 || numVal > 2) return reject("frequency_penalty must be -2..2");
          else next.frequencyPenalty = Number(numVal.toFixed(2));
        } else if (key === "max_tokens" || key === "max") {
          if (isReset) delete next.maxTokens;
          else if (!Number.isFinite(numVal) || !Number.isInteger(numVal) || numVal < 1) return reject("max_tokens must be integer >= 1");
          else next.maxTokens = numVal;
        } else if (key === "seed") {
          if (isReset) delete next.seed;
          else if (!Number.isFinite(numVal) || !Number.isInteger(numVal)) return reject("seed must be an integer");
          else next.seed = numVal;
        } else if (key === "auto_compact" || key === "autocompact") {
          if (isReset || rawVal === "on" || rawVal === "true") next.autoCompact = true;
          else if (rawVal === "off" || rawVal === "false") next.autoCompact = false;
          else return reject("auto_compact must be on | off");
        } else if (key === "compact_threshold" || key === "compact") {
          if (isReset) {
            next.compactThreshold = DEFAULT_SAMPLING_PREFS.compactThreshold;
          } else {
            const p = rawVal.endsWith("%") ? Number(rawVal.slice(0, -1)) : numVal;
            const ratio = p > 1 ? p / 100 : p;
            if (!Number.isFinite(ratio) || ratio < 0.3 || ratio > 0.95) return reject("compact_threshold must be 30%-95%");
            next.compactThreshold = Number(ratio.toFixed(2));
          }
        } else {
          return reject(`Unknown parameter "${key}"`);
        }
        applySamplingUpdate(next, isReset ? `Reset ${key} to default` : `Set ${key} = ${parts[1]}`);
        return;
      }
      if (lower === "/rename") {
        setRenameTarget({ sessionId, currentTitle: activeTitle });
        setModal("rename");
        return;
      }
      if (lower.startsWith("/rename ")) {
        const arg = trimmed.slice(8).trim();
        if (!arg || arg.toLowerCase() === "auto") {
          onRenameSession?.(sessionId, "", true);
          if (!onRenameSession) addMessage("reply", "info", "Auto-naming session");
        } else {
          onRenameSession?.(sessionId, arg, false);
          if (!onRenameSession) addMessage("reply", "info", `Renamed to "${arg}"`);
        }
        return;
      }
      if (lower === "/copy" || lower.startsWith("/copy ")) {
        const arg = lower.slice(5).trim();
        const target: "last" | "code" | "all" | "draft" =
          arg === "code" ? "code" : arg === "all" ? "all" : arg === "draft" ? "draft" : "last";
        handleCopy(target);
        return;
      }
      if (lower === "/home" || lower === "/agents") {
        navigate({ page: "home" });
        return;
      }
      if (lower === "/proxy") {
        navigate({ page: "proxy" });
        return;
      }
      if (lower === "/eval") {
        navigate({ page: "eval" });
        return;
      }
      if (lower === "/config daemon") {
        onRefreshConfig?.();
        setSettingsTab("daemon");
        setModal("settings");
        return;
      }
      if (lower === "/settings" || lower === "/config") {
        onRefreshConfig?.();
        setSettingsTab("appearance");
        setModal("settings");
        return;
      }
      if (lower === "/messages") {
        openMessages();
        return;
      }
      if (lower === "/new") {
        openNewInstance();
        return;
      }
      if (lower === "/branch" || lower === "/fork") {
        if (sessionId) onForkSession?.(sessionId);
        else addMessage("reply", "error", "Start a conversation before forking");
        return;
      }
      if (lower === "/clear") {
        onClearTurns?.(sessionId);
        return;
      }
      if (lower === "/clearqueue") {
        onClearQueue?.(sessionId);
        return;
      }
      if (lower === "/pop") {
        onPopQueued?.(sessionId);
        return;
      }
      if (lower.startsWith("/steer ")) {
        const msg = trimmed.slice(7).trim();
        if (msg) onSteerRun?.(msg, "inject", sessionId);
        return;
      }
      if (lower.startsWith("/now ")) {
        const msg = trimmed.slice(5).trim();
        if (msg) onSteerRun?.(msg, "interrupt", sessionId);
        return;
      }
      if (lower.startsWith("/queue ")) {
        const msg = trimmed.slice(7).trim();
        if (msg) onSubmitPrompt?.(msg, sessionId);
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
          addMessage("reply", "info", `Autonomy mode: ${mapped}`);
        } else {
          addMessage("reply", "error", "Usage: /mode strict | auto-edit | plan");
        }
        return;
      }
      if (lower === "/detach" || lower === "/exit" || lower === "/quit") {
        if (composerStateRef.current.hasDraft && lower !== "/detach") setModal("quit_confirm");
        else exit();
        return;
      }
      onSubmitPrompt?.(prompt, sessionId);
    },
    [
      addMessage,
      applySamplingUpdate,
      exit,
      jetbrainsCandidates,
      navigate,
      onClearQueue,
      onClearTurns,
      onChangeTranscriptMode,
      onCompactSession,
      onExportSession,
      onConnectJetBrains,
      onDeleteMCPServer,
      onDiscoverJetBrains,
      onForkSession,
      onPopQueued,
      onRefreshConfig,
      onRefreshModels,
      onRenameSession,
      onSteerRun,
      onSubmitPrompt,
      onTestMCPServer,
      onUpdateContextDirs,
      onUpdateWorkspace,
      onUpsertMCPServer,
      openMessages,
      openNewInstance,
      activeTitle,
      handleCopy,
      sampling,
      defaultContextDirs,
      sessionStates,
      sessions,
      transcriptMode,
      workspaceRoot,
    ],
  );

  const requestExit = useCallback(() => {
    if (composerStateRef.current.hasDraft) setModal("quit_confirm");
    else exit();
  }, [exit]);

  useInput(
    (input, key) => {
      if (isMouseSequence(input)) {
        return;
      }
      if (isAltH(input, key)) {
        setHelpOpen((open) => !open);
        return;
      }
      if (helpOpen) {
        return;
      }

      if (key.ctrl && input === "c") {
        if (route.page === "agent" && composerStateRef.current.hasDraft && !effectiveApproval && modal === null) {
          setClearDraftSignal((n) => n + 1);
          lastCtrlCRef.current = 0;
          return;
        }
        if (route.page === "agent" && effectiveStatus === "running" && onCancelRun) {
          onCancelRun(route.sessionId);
          lastCtrlCRef.current = 0;
          return;
        }
        const now = Date.now();
        if (now - lastCtrlCRef.current <= 1500) {
          exit();
        } else {
          lastCtrlCRef.current = now;
          addMessage("reply", "info", "Press Ctrl+C again to detach");
        }
        return;
      }

      if (modal !== null) {
        return;
      }

      // Clear replies (and expired error news) on any regular keypress.
      setStatusLog((prev) => onStatusKeyPressed(prev));

      if (isAltBracketLeft(input, key)) {
        navigate({ page: "home" });
        return;
      }
      if (isAltBracketRight(input, key)) {
        navigate({ page: "agent", sessionId: lastAgentSessionId });
        return;
      }
      if (key.meta && input.toLowerCase() === "j") {
        const waiting =
          allPendingApprovals[0]?.session_id ??
          sessions.find((s) => s.status === "waiting_approval")?.session_id;
        if (waiting) openSession(waiting);
        else addMessage("reply", "info", "No instances waiting for approval");
        return;
      }
      if (key.meta && input.toLowerCase() === "p") {
        setModal("palette");
        return;
      }
      if (key.ctrl && input === "k") {
        const hasQueuedHere =
          route.page === "agent" && (currentAgentState?.queuedRuns ?? queuedRuns).length > 0;
        if (!hasQueuedHere && allPendingApprovals.length > 0 && onDecideApproval) {
          const ap = allPendingApprovals[0]!;
          onDecideApproval(ap.approval_id, "approve_once", ap.session_id);
          return;
        }
      }
      if (key.ctrl && input === "m") {
        onRefreshModels?.();
        setModal("models");
        return;
      }
      if (key.ctrl && input === "n") {
        openNewInstance();
        return;
      }
      if (key.ctrl && input === "l") {
        setStatusLog((prev) => ({ ...prev, activeId: null }));
        onRefreshSessions?.();
        addMessage("reply", "info", "Refreshed");
        return;
      }
      if (key.ctrl && input === "q") {
        requestExit();
        return;
      }

      if (slashTabConsumedRef.current) {
        slashTabConsumedRef.current = false;
      }
    },
    { isActive: true },
  );

  const helpSpec = (() => {
    if (modal === "palette") {
      return {
        dialogMode: true,
        areaTitle: "Commands",
        areaEntries: [
          ["Type", "Filter by CamelHumps"],
          ["Up/Down / Wheel", "Move selection"],
          ["Enter", "Run selected command"],
          ["Esc", "Cancel"],
        ] as Array<[string, string]>,
      };
    }
    if (modal === "models") {
      return {
        dialogMode: true,
        areaTitle: "Select model",
        areaEntries: [
          ["Type", "Filter models"],
          ["Up/Down / Wheel", "Move selection"],
          ["Enter", "Select model"],
          ["Ctrl+R", "Refresh from proxy"],
          ["Esc", "Cancel"],
        ] as Array<[string, string]>,
      };
    }
    if (modal === "settings") {
      return {
        dialogMode: true,
        areaTitle: "Settings",
        areaEntries: [
          ["1 - 4", "Appearance / Model / MCP / Daemon"],
          ["Up/Down", "Move focus / preview theme"],
          ["Left/Right", "Tweak value / icons"],
          ["a / d / J / t", "Add / scan / JetBrains / test"],
          ["Backspace / R", "Reset row / reset all"],
          ["Ctrl+Enter", "Keep & reload config"],
          ["Esc", "Cancel & revert"],
        ] as Array<[string, string]>,
      };
    }
    if (modal === "workspace") {
      return {
        dialogMode: true,
        areaTitle: "Workspace & Dirs",
        areaEntries: [
          ["p", "Edit primary workspace"],
          ["a", "Add context/sandbox dir"],
          ["m / Space", "Toggle rw / ro"],
          ["x / Del", "Remove selected dir"],
          ["Esc", "Close"],
        ] as Array<[string, string]>,
      };
    }
    if (modal === "messages") {
      return {
        dialogMode: true,
        areaTitle: "Messages",
        areaEntries: [
          ["Up/Down / Wheel", "Move selection"],
          ["Esc", "Close"],
        ] as Array<[string, string]>,
      };
    }
    if (modal === "trace_detail") {
      return {
        dialogMode: true,
        areaTitle: "Trace detail",
        areaEntries: [
          ["Tab", "Cycle All / Request / Response"],
          ["j/k / Up/Down", "Scroll lines"],
          ["PgUp/PgDn / g/G", "Page or jump"],
          ["Esc / q", "Close"],
        ] as Array<[string, string]>,
      };
    }
    if (modal === "stop_confirm" || modal === "delete_confirm" || modal === "quit_confirm") {
      return {
        dialogMode: true,
        areaTitle:
          modal === "stop_confirm"
            ? "Stop instance"
            : modal === "delete_confirm"
              ? "Delete instance"
              : "Unsaved draft",
        areaEntries: [
          ["Ctrl+Enter", "Confirm"],
          ["Left/Right", "Move button focus"],
          ["Space", "Press focused button"],
          ["Esc", "Cancel"],
        ] as Array<[string, string]>,
      };
    }
    if (route.page === "home") {
      return {
        dialogMode: false,
        areaTitle: "Instances",
        areaEntries: [
          ["Up/Down / Wheel", "Select instance"],
          ["Click / Dbl-Click", "Select / open row"],
          ["Space", "Preview digest dock"],
          ["1 / 2 (in dock)", "Allow once / deny"],
          ["Enter", "Open instance"],
          ["n / p / s / F", "New / pin / stop / fork"],
          ["w / W", "Default / session dirs"],
          ["R / d / Del", "Rename / delete instance"],
          ["/  s:needs w:dir", "Search & filter"],
          ["Left / Right", "Switch page"],
        ] as Array<[string, string]>,
      };
    }
    if (route.page === "agent") {
      return {
        dialogMode: false,
        areaTitle: "Prompt & Approval",
        areaEntries: [
          ["Enter", "Send prompt"],
          ["Shift+Enter/Ctrl+J", "Insert newline"],
          ["Shift+Tab", "Cycle mode"],
          ["Alt+M", "Queue / steer / now"],
          ["Alt+C / /copy", "Copy reply (code | all)"],
          ["Ctrl+V / /paste", "Paste clipboard"],
          ["/rename [auto]", "Rename session"],
          ["/dirs /add-dir /cd", "Workspace & sandbox dirs"],
          ["Ctrl+O / /view", "Expand / condense context"],
          ["Ctrl+T / /thoughts", "Toggle thoughts only"],
          ["Drag rail / Wheel", "Scroll transcript"],
          ["y/1 s n/2 Esc", "Allow / session / deny"],
        ] as Array<[string, string]>,
      };
    }
    if (route.page === "proxy") {
      return {
        dialogMode: false,
        areaTitle: "Proxy",
        areaEntries: [
          ["Up/Down / Wheel", "Select trace"],
          ["Enter", "Inspect trace detail"],
          ["Left / Right", "Switch page"],
          ["/", "Filter traces"],
          ["c / r", "Save cassette / replay"],
        ] as Array<[string, string]>,
      };
    }
    return {
      dialogMode: false,
      areaTitle: "Evals",
      areaEntries: [
        ["Up/Down / Wheel", "Select model row"],
        ["Left / Right", "Switch page"],
        ["Enter", "Toggle failing diffs"],
        ["f / R / e", "Filter / run / export"],
      ] as Array<[string, string]>,
    };
  })();

  const focusRegion = (() => {
    if (helpOpen) return "Help";
    if (modal === "palette") return "Commands";
    if (modal === "models") return "Models";
    if (modal === "settings") return "Settings";
    if (modal === "workspace") return "Workspace";
    if (modal === "messages") return "Messages";
    if (modal === "trace_detail") return "Trace detail";
    if (modal === "rename") return "Rename";
    if (modal === "stop_confirm") return "Stop instance";
    if (modal === "delete_confirm") return "Delete instance";
    if (modal === "quit_confirm") return "Confirm";
    if (route.page === "home") return homeFiltering ? "Search" : "Instances";
    if (route.page === "proxy") return proxyFiltering ? "Search" : "Proxy";
    if (route.page === "eval") return "Evals";
    if (effectiveApproval) return "Approval";
    return composerTyping ? "Prompt" : "Instance";
  })();

  const activeEntry = activeStatusEntry(statusLog);
  const globalExtraDirs = daemonConfig?.sandbox.extra_dirs ?? [];
  const effectiveAgentWS =
    currentAgentState?.workspaceRoot ?? effectiveSession?.workspace_root ?? workspaceRoot;
  const effectiveSessionDirs =
    currentAgentState?.contextDirs ??
    effectiveSession?.context_dirs ??
    (route.page === "agent" && route.sessionId ? [] : defaultContextDirs);
  const effectiveExtraDirCount = dedupContextDirsCount(effectiveSessionDirs, globalExtraDirs);
  const defaultExtraDirCount = dedupContextDirsCount(defaultContextDirs, globalExtraDirs);
  const agentWs = shortenHome(effectiveAgentWS);
  const extraDirSuffix =
    effectiveExtraDirCount > 0
      ? ` (+${effectiveExtraDirCount} dir${effectiveExtraDirCount === 1 ? "" : "s"})`
      : "";
  const restingText =
    route.page === "home"
      ? "Enter open · n new · w dirs · R rename · d delete · F fork · s stop · Space info"
      : route.page === "agent"
        // noinspection HttpUrlsUsage
        ? `${agentWs}${extraDirSuffix}${termWidth >= 92 ? ` • http://${health.proxy_listen}` : ""}${termWidth >= 118 ? " • Shift+Tab mode · Alt+C copy · /dirs" : ""}`
        : route.page === "proxy"
          ? `${traces.length} trace${traces.length === 1 ? "" : "s"} · Enter inspect · / filter · c cassette · r replay`
          : `${evalRuns.length} eval run${evalRuns.length === 1 ? "" : "s"} · Enter diffs · f failing · R run`;

  const agentModelMeta = models.find((m) => m.id === effectiveModel);
  const effectiveCtxWindow =
    effectiveSession?.context_window && effectiveSession.context_window > 0
      ? effectiveSession.context_window
      : agentModelMeta?.contextWindow ?? 0;
  const hasCtxTokens = typeof effectiveSession?.context_tokens === "number";
  const effectiveCtxTokens = hasCtxTokens ? effectiveSession!.context_tokens! : 0;
  const ctxMeterText =
    hasCtxTokens && effectiveCtxWindow > 0
      ? `${effectiveCtxTokens > 0 ? formatCtx(effectiveCtxTokens) : "0"}/${formatCtx(effectiveCtxWindow)}`
      : formatCtx(effectiveCtxWindow);
  const ctxRatio =
    hasCtxTokens && effectiveCtxWindow > 0 ? effectiveCtxTokens / effectiveCtxWindow : 0;
  const ctxColor =
    ctxRatio >= sampling.compactThreshold
      ? th.error
      : ctxRatio >= sampling.compactThreshold * 0.8
        ? th.warning
        : th.readOnly;
  const tempTag =
    sampling.temperature !== undefined && termWidth >= 120 ? `T=${sampling.temperature}` : "";
  const agentModelName = effectiveModel || "default";
  const agentModelText = `${agentModelName}${ctxMeterText ? ` (${ctxMeterText})` : ""}`;
  const agentPolicyLabel =
    effectiveProfile === "plan-readonly"
      ? "◎ plan"
      : effectiveProfile === "auto-edit"
        ? "◐ auto-edit"
        : "● strict";
  const agentPolicyColor =
    effectiveProfile === "plan-readonly"
      ? th.info
      : effectiveProfile === "auto-edit"
        ? th.warning
        : th.success;
  const viewBadgeLabel =
    displayFlags.showThinking && displayFlags.toolVerbose
      ? "⊞ expanded"
      : !displayFlags.showThinking && !displayFlags.toolVerbose
        ? termWidth >= 104
          ? "⊟ compact"
          : ""
        : displayFlags.showThinking
          ? "⊞ thoughts"
          : "⊞ turns";
  const viewBadgeColor =
    displayFlags.showThinking
      ? th.violet
      : displayFlags.toolVerbose
        ? th.info
        : th.readOnly;
  const agentCompacted = currentAgentState ? currentAgentState.compactedCount : compactedCount;
  const agentBudget = currentAgentState ? currentAgentState.budgetSummary : budgetSummary;
  const showAgentExtras = route.page === "agent" && termWidth >= 108;
  const rightHeaderPlain =
    route.page === "agent"
      ? `${agentModelText}${tempTag ? `  •  ${tempTag}` : ""}  •  ${agentPolicyLabel}${viewBadgeLabel ? `  •  ${viewBadgeLabel}` : ""}${showAgentExtras && agentCompacted > 0 ? `  •  c:${agentCompacted}` : ""}${showAgentExtras && agentBudget ? `  •  ${agentBudget}` : ""}  •  ● ${health.status}`
      // noinspection HttpUrlsUsage
      : `${termWidth >= 78 ? `http://${health.proxy_listen}  •  ` : ""}● ${health.status}${termWidth >= 64 ? `  •  v${health.version}` : ""}`;
  const leftHeaderMax = Math.max(12, termWidth - rightHeaderPlain.length - 7);
  const breadcrumbMax = Math.max(8, leftHeaderMax - brandLabel.length - instLabel.length - 5);

  const bodyActive = modal === null && !helpOpen;

  return (
    <ThemeContext.Provider value={th}>
      <IconContext.Provider value={iconStyle}>
        <Box flexDirection="column" width={termWidth} height={termHeight}>
          {/* Full-width 1-row top navigation header (all status/mode/model metadata lives here) */}
          <Box
            width={termWidth}
            height={2}
            flexShrink={0}
            paddingLeft={1}
            paddingRight={2}
            justifyContent="space-between"
            borderStyle="single"
            borderBottom
            borderTop={false}
            borderLeft={false}
            borderRight={false}
            borderColor={th.border}
          >
            <Box gap={2} flexShrink={1}>
              <Text bold color={th.gold}>
                {brandLabel}
              </Text>
              {route.page === "agent" ? (
                <Text>
                  <Text color={th.readOnly}>{instLabel}</Text>
                  <Text color={th.muted}> › </Text>
                  <Text color={th.text} bold>
                    {truncateText(activeTitle || route.sessionId || "New instance", breadcrumbMax)}
                  </Text>
                </Text>
              ) : (
                <>
                  <Text color={route.page === "home" ? th.gold : th.readOnly} bold={route.page === "home"}>
                    {instLabel}
                  </Text>
                  <Text color={route.page === "proxy" ? th.gold : th.readOnly} bold={route.page === "proxy"}>
                    {proxyLabel}
                  </Text>
                  <Text color={route.page === "eval" ? th.gold : th.readOnly} bold={route.page === "eval"}>
                    {evalLabel}
                  </Text>
                </>
              )}
            </Box>
            <Box flexShrink={0}>
              {route.page === "agent" ? (
                <Text>
                  <Text color={th.readOnly}>{agentModelName}</Text>
                  {ctxMeterText ? (
                    <Text color={ctxColor}>{` (${ctxMeterText})`}</Text>
                  ) : null}
                  {tempTag ? (
                    <>
                      <Text color={th.muted}>{"  •  "}</Text>
                      <Text color={th.gold}>{tempTag}</Text>
                    </>
                  ) : null}
                  <Text color={th.muted}>{"  •  "}</Text>
                  <Text color={agentPolicyColor}>{agentPolicyLabel}</Text>
                  {viewBadgeLabel ? (
                    <>
                      <Text color={th.muted}>{"  •  "}</Text>
                      <Text color={viewBadgeColor}>{viewBadgeLabel}</Text>
                    </>
                  ) : null}
                  {showAgentExtras && agentCompacted > 0 ? (
                    <Text color={th.violet}>{`  •  c:${agentCompacted}`}</Text>
                  ) : null}
                  {showAgentExtras && agentBudget ? (
                    <Text color={th.success}>{`  •  ${agentBudget}`}</Text>
                  ) : null}
                  <Text color={th.muted}>{"  •  "}</Text>
                  <Text color={health.status === "ok" ? th.success : th.error}>● {health.status}</Text>
                </Text>
              ) : (
                <Text color={health.status === "ok" ? th.success : th.error}>
                  {termWidth >= 78 ? (
                    // noinspection HttpUrlsUsage
                    <Text color={th.readOnly}>{`http://${health.proxy_listen}  •  `}</Text>
                  ) : null}
                  ● {health.status}
                  {termWidth >= 64 ? <Text color={th.readOnly}>  •  v{health.version}</Text> : null}
                </Text>
              )}
            </Box>
          </Box>

          {/* Centered responsive main page column OR centered modal overlay */}
          <Box
            flexGrow={1}
            flexShrink={1}
            flexDirection="column"
            width={termWidth}
            height={bodyHeight}
            overflowY="hidden"
            justifyContent={modal !== null || helpOpen ? "center" : "flex-start"}
            alignItems="center"
          >
            {helpOpen ? (
              <HelpModal
                areaTitle={helpSpec.areaTitle}
                areaEntries={helpSpec.areaEntries}
                globalEntries={GLOBAL_HELP}
                dialogMode={helpSpec.dialogMode}
                maxWidth={termWidth}
                isActive={helpOpen}
                onClose={() => setHelpOpen(false)}
              />
            ) : modal === "palette" ? (
              <CommandPalette
                commands={availableCommands}
                maxWidth={termWidth}
                maxHeight={bodyHeight}
                mouseEvent={mouseEvent}
                isActive={modal === "palette"}
                onRun={runPaletteCommand}
                onClose={() => setModal(null)}
              />
            ) : modal === "models" ? (
              <ModelPicker
                models={models}
                activeModel={effectiveModel}
                maxWidth={termWidth}
                maxHeight={bodyHeight}
                mouseEvent={mouseEvent}
                isActive={modal === "models"}
                onSelect={(id) => onSelectModel?.(id, route.page === "agent" ? route.sessionId : undefined)}
                onRefresh={() => onRefreshModels?.()}
                onClose={() => setModal(null)}
              />
            ) : modal === "settings" ? (
              <SettingsDialog
                initialTheme={themeId}
                initialIconStyle={iconStyle}
                initialGraphicsMode={graphicsMode}
                initialTranscriptMode={transcriptMode}
                initialSampling={sampling}
                initialTab={settingsTab}
                daemonConfig={daemonConfig}
                mcpProbes={mcpProbes}
                jetbrainsCandidates={jetbrainsCandidates}
                jetbrainsDiscovering={jetbrainsDiscovering}
                graphicsReason={graphicsReason}
                maxWidth={termWidth}
                isActive={modal === "settings"}
                onPreview={(t, ic, gm, _s, tm) => {
                  setThemeId(t);
                  setIconStyle(ic);
                  setGraphicsMode(gm);
                  if (tm) setTranscriptMode(tm);
                }}
                onKeep={(t, ic, gm, nextSampling, tm) => {
                  const nextTM = tm ?? transcriptMode;
                  setThemeId(t);
                  setIconStyle(ic);
                  setGraphicsMode(gm);
                  setTranscriptMode(nextTM);
                  setDisplayFlags({
                    showThinking: nextTM === "expanded",
                    toolVerbose: nextTM === "expanded",
                  });
                  setSampling(nextSampling);
                  onSavePreferences?.(t, ic, gm, nextSampling, nextTM);
                  addMessage("reply", "info", "Settings kept");
                  setModal(null);
                }}
                onCancel={(t, ic, gm, _s, tm) => {
                  setThemeId(t);
                  setIconStyle(ic);
                  setGraphicsMode(gm);
                  if (tm) setTranscriptMode(tm);
                  setModal(null);
                }}
                onSaveDaemonConfig={onSaveDaemonConfig}
                onUpsertMCPServer={onUpsertMCPServer}
                onDeleteMCPServer={onDeleteMCPServer}
                onTestMCPServer={onTestMCPServer}
                onDiscoverJetBrains={onDiscoverJetBrains}
                onConnectJetBrains={onConnectJetBrains}
              />
            ) : modal === "workspace" && workspaceTarget ? (
              (() => {
                const tSid = workspaceTarget.sessionId;
                const tSession = tSid ? sessions.find((s) => s.session_id === tSid) : undefined;
                const tState = tSid ? sessionStates?.[tSid] : sessionStates?.["__draft__"];
                const tWS = tState?.workspaceRoot ?? tSession?.workspace_root ?? workspaceRoot;
                const tDirs =
                  tState?.contextDirs ?? tSession?.context_dirs ?? (tSid ? [] : defaultContextDirs);
                return (
                  <WorkspaceDialog
                    title={
                      tSid
                        ? `Workspace · ${truncateText(tSession?.title || tSid, 32)}`
                        : "Default Workspace & Context Dirs"
                    }
                    primaryWorkspace={tWS}
                    sessionDirs={tDirs}
                    globalDirs={globalExtraDirs}
                    canEditGlobal={Boolean(onUpdateGlobalDirs)}
                    maxWidth={termWidth}
                    isActive={modal === "workspace"}
                    onReadClipboard={onReadClipboard}
                    onUpdateWorkspace={(nextPath) => {
                      if (onUpdateWorkspace) onUpdateWorkspace(tSid, nextPath);
                      else addMessage("reply", "info", `Workspace set to ${shortenHome(nextPath)}`);
                    }}
                    onUpdateSessionDirs={(nextDirs) => {
                      if (onUpdateContextDirs) onUpdateContextDirs(tSid, nextDirs);
                      else addMessage("reply", "info", `Updated context dirs (${nextDirs.length})`);
                    }}
                    onUpdateGlobalDirs={onUpdateGlobalDirs}
                    onClose={() => {
                      setWorkspaceTarget(null);
                      setModal(null);
                    }}
                  />
                );
              })()
            ) : modal === "messages" ? (
              <MessagesDialog
                entries={statusLog.entries}
                maxWidth={termWidth}
                maxHeight={bodyHeight}
                mouseEvent={mouseEvent}
                isActive={modal === "messages"}
                onClose={() => setModal(null)}
              />
            ) : modal === "trace_detail" && inspectedTrace ? (
              <TraceDetailModal
                trace={inspectedTrace}
                detail={selectedTraceDetail}
                maxWidth={termWidth}
                maxHeight={bodyHeight}
                mouseEvent={mouseEvent}
                isActive={modal === "trace_detail"}
                onClose={() => {
                  setInspectedTrace(null);
                  setModal(null);
                }}
              />
            ) : modal === "rename" && renameTarget ? (
              <RenameDialog
                initialTitle={renameTarget.currentTitle}
                canAutoGenerate={Boolean(renameTarget.sessionId)}
                maxWidth={termWidth}
                isActive={modal === "rename"}
                onReadClipboard={onReadClipboard}
                onSave={(nextTitle) => {
                  onRenameSession?.(renameTarget.sessionId, nextTitle, false);
                  if (!onRenameSession) addMessage("reply", "info", `Renamed to "${nextTitle}"`);
                  setRenameTarget(null);
                  setModal(null);
                }}
                onAutoName={() => {
                  onRenameSession?.(renameTarget.sessionId, "", true);
                  if (!onRenameSession) addMessage("reply", "info", "Auto-naming session");
                  setRenameTarget(null);
                  setModal(null);
                }}
                onCancel={() => {
                  setRenameTarget(null);
                  setModal(null);
                }}
              />
            ) : modal === "stop_confirm" && stopTarget ? (
              <ConfirmDialog
                title="Stop instance"
                lines={[
                  `Stop "${truncateText(stopTarget.title || stopTarget.last_prompt || stopTarget.session_id, 48)}"?`,
                  "The active run will be cancelled. Completed turns stay saved.",
                ]}
                actions={[
                  { id: "stop", label: "Ctrl+Enter Stop", variant: "danger", isConfirm: true },
                  { id: "cancel", label: "Esc Cancel", variant: "secondary", isCancel: true },
                ]}
                maxWidth={termWidth}
                isActive={modal === "stop_confirm"}
                onAction={(id) => {
                  if (id === "stop") {
                    onStopSession?.(stopTarget);
                    addMessage("reply", "info", `Stopped ${stopTarget.session_id}`);
                  }
                  setStopTarget(null);
                  setModal(null);
                }}
              />
            ) : modal === "delete_confirm" && deleteTarget ? (
              <ConfirmDialog
                title="Delete instance"
                lines={[
                  `Delete "${truncateText(deleteTarget.title || deleteTarget.last_prompt || deleteTarget.session_id, 48)}"?`,
                  deleteTarget.status === "running" ||
                  deleteTarget.status === "waiting_approval" ||
                  deleteTarget.status === "queued"
                    ? "Active and queued runs will be cancelled and all saved turns and artifacts will be permanently removed."
                    : "All saved turns and artifacts will be permanently removed.",
                ]}
                actions={[
                  { id: "delete", label: "y / Ctrl+Enter Delete", variant: "danger", keyChar: "y", isConfirm: true },
                  { id: "cancel", label: "Esc Cancel", variant: "secondary", isCancel: true },
                ]}
                maxWidth={termWidth}
                isActive={modal === "delete_confirm"}
                onAction={(id) => {
                  if (id === "delete") {
                    if (lastAgentSessionId === deleteTarget.session_id) {
                      setLastAgentSessionId(undefined);
                    }
                    onDeleteSession?.(deleteTarget);
                    if (!onDeleteSession) {
                      addMessage("reply", "info", `Deleted ${deleteTarget.session_id}`);
                    }
                  }
                  setDeleteTarget(null);
                  setModal(null);
                }}
              />
            ) : modal === "quit_confirm" ? (
              <ConfirmDialog
                title="Unsaved draft"
                lines={[
                  "You have unsent text in the prompt.",
                  "Discard it and detach? Running daemon jobs keep running.",
                ]}
                actions={[
                  { id: "discard", label: "Ctrl+Enter Discard", variant: "danger", isConfirm: true },
                  { id: "stay", label: "Esc Keep writing", variant: "secondary", isCancel: true },
                ]}
                maxWidth={termWidth}
                isActive={modal === "quit_confirm"}
                onAction={(id) => {
                  setModal(null);
                  if (id === "discard") exit();
                }}
              />
            ) : route.page === "home" ? (
              <InstancesHome
                sessions={sessions}
                defaultWorkspace={workspaceRoot}
                defaultContextDirCount={defaultExtraDirCount}
                graphicsEnabled={graphicsEnabled}
                loading={homeLoading}
                reloading={homeReloading}
                loadError={homeLoadError}
                innerWidth={contentWidth}
                viewportRows={bodyHeight}
                bodyTopRow={3}
                railCol={railCol}
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                onFilterFocusChange={setHomeFiltering}
                onOpenSession={openSession}
                onNewInstance={openNewInstance}
                onOpenWorkspace={() => {
                  setWorkspaceTarget({ sessionId: undefined });
                  setModal("workspace");
                }}
                onEditSessionWorkspace={(ses) => {
                  setWorkspaceTarget({ sessionId: ses.session_id });
                  setModal("workspace");
                }}
                onForkSession={(sid) => onForkSession?.(sid)}
                onStopSession={(ses) => {
                  if (ses.status === "running" || ses.status === "waiting_approval" || ses.status === "queued") {
                    onStopSession?.(ses);
                    addMessage("reply", "info", `Stopped ${ses.session_id}`);
                  } else {
                    addMessage("reply", "info", "Instance is not running");
                  }
                }}
                onRenameSession={(ses) => {
                  setRenameTarget({
                    sessionId: ses.session_id,
                    currentTitle: ses.title || "",
                  });
                  setModal("rename");
                }}
                onDeleteSession={(ses) => {
                  setDeleteTarget(ses);
                  setModal("delete_confirm");
                }}
                onReadClipboard={onReadClipboard}
                onQuickDecideApproval={handleQuickDecideApproval}
                onStepPage={stepPage}
                onOpenHelp={() => setHelpOpen(true)}
                onRefresh={() => onRefreshSessions?.()}
              />
            ) : route.page === "proxy" ? (
              <ProxyInspector
                proxyListen={health.proxy_listen}
                lanes={health.lanes}
                traces={traces}
                selectedDetail={selectedTraceDetail}
                initialSelectedTraceId={proxySelectedTraceId}
                innerWidth={contentWidth}
                viewportRows={bodyHeight}
                bodyTopRow={3}
                railCol={railCol}
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                onFilterFocusChange={setProxyFiltering}
                onSelectTrace={(traceId) => {
                  setProxySelectedTraceId(traceId);
                  onSelectTrace?.(traceId);
                }}
                onInspectTrace={(tr) => {
                  setProxySelectedTraceId(tr.trace_id);
                  setInspectedTrace(tr);
                  setModal("trace_detail");
                }}
                onSaveCassette={onSaveCassette}
                onReplay={onReplayTrace}
                onStepPage={stepPage}
                onOpenHelp={() => setHelpOpen(true)}
              />
            ) : route.page === "eval" ? (
              <EvalRunner
                runs={evalRuns}
                activeDetail={activeEvalDetail}
                innerWidth={contentWidth}
                viewportRows={bodyHeight}
                bodyTopRow={3}
                railCol={railCol}
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                onRunEval={onRunEval}
                onExportEval={onExportEval}
                onStepPage={stepPage}
                onOpenHelp={() => setHelpOpen(true)}
              />
            ) : (
              <AgentWorkspace
                turns={currentAgentState ? currentAgentState.turns : turns}
                activeThinking={currentAgentState ? currentAgentState.activeThinking : activeThinking}
                activeText={currentAgentState ? currentAgentState.activeText : activeText}
                activeStatus={effectiveStatus}
                activeStartedAtMs={currentAgentState?.activeStartedAtMs}
                steps={currentAgentState ? currentAgentState.steps : steps}
                steers={currentAgentState ? currentAgentState.steers : steers}
                queuedRuns={currentAgentState ? currentAgentState.queuedRuns : queuedRuns}
                pendingApproval={effectiveApproval}
                viewportRows={bodyHeight}
                innerWidth={contentWidth}
                bodyTopRow={3}
                railCol={railCol}
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                transcriptMode={transcriptMode}
                thoughtsToggleSignal={thoughtsToggleSignal}
                clearDraftSignal={clearDraftSignal}
                injectedDraft={currentAgentState?.injectedDraft ?? null}
                onChangeTranscriptMode={(nextMode) => {
                  setTranscriptMode(nextMode);
                  setDisplayFlags({
                    showThinking: nextMode === "expanded",
                    toolVerbose: nextMode === "expanded",
                  });
                  onChangeTranscriptMode?.(nextMode);
                  addMessage(
                    "reply",
                    "info",
                    nextMode === "expanded"
                      ? "View: expanded (full thoughts & turns)"
                      : "View: compact (folded thoughts & turns)",
                  );
                }}
                onDisplayFlagsChange={setDisplayFlags}
                onComposerStateChange={handleComposerStateChange}
                onSlashTabConsumed={() => {
                  slashTabConsumedRef.current = true;
                }}
                onSubmitPrompt={(p) => handleSlashOrPrompt(p, route.sessionId)}
                onSteerRun={(msg, mode) => onSteerRun?.(msg, mode, route.sessionId)}
                onPopQueued={() => onPopQueued?.(route.sessionId)}
                onCyclePolicyProfile={() => {
                  if (onCyclePolicyProfile) onCyclePolicyProfile(route.sessionId);
                  else {
                    setLocalProfile((p) => {
                      const next = PROFILE_ORDER[(PROFILE_ORDER.indexOf(p) + 1) % PROFILE_ORDER.length]!;
                      addMessage("reply", "info", `Autonomy mode: ${next}`);
                      return next;
                    });
                  }
                }}
                onCancelRun={() => onCancelRun?.(route.sessionId)}
                onDecideApproval={(id, dec) => onDecideApproval?.(id, dec, route.sessionId)}
                onOpenModelPicker={() => {
                  onRefreshModels?.();
                  setModal("models");
                }}
                onOpenHelp={() => setHelpOpen(true)}
                onCopy={handleCopy}
                onRequestPaste={onReadClipboard}
                onBackHome={() => navigate({ page: "home" })}
                onRequestExit={requestExit}
              />
            )}
          </Box>

          {/* Full-width bottom status bar (clickable ⚠ n, theme, ? /help) */}
          <AppStatusBar
            width={termWidth}
            focusRegion={focusRegion}
            messageText={activeEntry?.text ?? ""}
            messageSeverity={activeEntry?.severity ?? "info"}
            restingText={restingText}
            unreadErrors={unreadErrors}
            themeName={th.name}
          />
        </Box>
      </IconContext.Provider>
    </ThemeContext.Provider>
  );
}
