import { Box, Text, useApp, useInput } from "ink";
import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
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
import { CommandPalette, type PaletteCommand } from "./CommandPalette.js";
import { EvalRunner } from "./EvalRunner.js";
import { HelpModal } from "./HelpModal.js";
import { InstancesHome } from "./InstancesHome.js";
import { isAltBracketLeft, isAltBracketRight, useRawSpecialKeys } from "./keys.js";
import type { GraphicsMode } from "./kittyGraphics.js";
import { useTerminalSize } from "./layout.js";
import { MessagesDialog } from "./MessagesDialog.js";
import { ModelPicker } from "./ModelPicker.js";
import {
  isMouseSequence,
  useMouseTracking,
  type MouseEvent,
  type TaggedMouseEvent,
} from "./mouse.js";
import { ProxyInspector } from "./ProxyInspector.js";
import { SettingsDialog } from "./SettingsDialog.js";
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
  | "messages"
  | "stop_confirm"
  | "delete_confirm"
  | "quit_confirm"
  | null;

const PAGE_CYCLE: Array<"home" | "proxy" | "eval"> = ["home", "proxy", "eval"];

export interface SessionAgentState {
  sessionId?: string;
  title?: string;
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
  onDeleteSession?: (session: Session) => void;
  onRefreshSessions?: () => void;
  onSavePreferences?: (theme: ThemeId, iconStyle: IconStyle, graphicsMode: GraphicsMode) => void;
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
  ["F1 / ?", "Help shortcuts & mouse"],
  ["Click / Wheel", "Nav, select, open, scroll"],
];

function routeKey(r: Route): string {
  return r.page === "agent" ? r.sessionId ?? "__draft__" : "";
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
  onDeleteSession,
  onRefreshSessions,
  onSavePreferences,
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
  const graphicsEnabled =
    graphicsMode === "on" || (graphicsMode === "auto" && graphicsSupported);
  const [localProfile, setLocalProfile] = useState<PolicyProfile>(policyProfile);
  const [modal, setModal] = useState<ModalKind>(null);
  const [helpOpen, setHelpOpen] = useState(false);
  const [stopTarget, setStopTarget] = useState<Session | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<Session | null>(null);
  const [clearDraftSignal, setClearDraftSignal] = useState(0);
  const [statusLog, setStatusLog] = useState<StatusLogState>(createStatusLog);
  const [homeFiltering, setHomeFiltering] = useState(false);
  const [proxyFiltering, setProxyFiltering] = useState(false);
  const [mouseEvent, setMouseEvent] = useState<TaggedMouseEvent | null>(null);
  const mouseSeqRef = useRef(1);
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
  const { termWidth, termHeight, contentWidth, bodyHeight } = useTerminalSize();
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
      setMouseEvent({ seq: mouseSeqRef.current++, event: ev });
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
    ];
    if (route.page === "home") {
      cmds.push({ id: "refresh_sessions", label: "Refresh instances", keys: "r" });
    }
    if (route.page === "agent") {
      cmds.push({ id: "clear_transcript", label: "Clear transcript", keys: "/clear" });
      cmds.push({ id: "cycle_mode", label: "Cycle autonomy mode", keys: "Shift+Tab" });
      if (effectiveStatus === "running") {
        cmds.push({ id: "stop_run", label: "Stop active run", keys: "Esc" });
      }
      if ((currentAgentState?.queuedRuns ?? queuedRuns).length > 0) {
        cmds.push({ id: "clear_queue", label: "Clear queued runs", keys: "/clearqueue" });
      }
    }
    cmds.push({ id: "open_help", label: "Help shortcuts & mouse", keys: "F1 / ?" });
    cmds.push({ id: "quit", label: "Detach AI-d", keys: "Ctrl+C x2" });
    return cmds;
  }, [route.page, effectiveStatus, currentAgentState?.queuedRuns, queuedRuns]);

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
        case "select_model":
          onRefreshModels?.();
          setModal("models");
          break;
        case "open_messages":
          openMessages();
          break;
        case "open_settings":
          setModal("settings");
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
      onClearQueue,
      onClearTurns,
      onCyclePolicyProfile,
      onRefreshModels,
      onRefreshSessions,
      openMessages,
      openNewInstance,
      route,
    ],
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
      if (lower === "/settings" || lower === "/config") {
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
      exit,
      navigate,
      onClearQueue,
      onClearTurns,
      onForkSession,
      onPopQueued,
      onRefreshModels,
      onSteerRun,
      onSubmitPrompt,
      openMessages,
      openNewInstance,
    ],
  );

  const requestExit = useCallback(() => {
    if (composerStateRef.current.hasDraft) setModal("quit_confirm");
    else exit();
  }, [exit]);

  useRawSpecialKeys({
    isActive: true,
    onF1: () => {
      setHelpOpen((open) => !open);
    },
  });

  useInput(
    (input, key) => {
      if (helpOpen || isMouseSequence(input)) {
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
          ["Up/Down", "Preview theme"],
          ["Left/Right", "Preview icons / graphics"],
          ["Tab", "Move focus"],
          ["Ctrl+Enter", "Keep settings"],
          ["Esc", "Cancel & revert"],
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
          ["d / Del", "Delete instance"],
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
          ["Ctrl+A / Ctrl+E", "Start / end of line"],
          ["Ctrl+D / Ctrl+Z", "Fwd-del or exit / undo"],
          ["Ctrl+O / Ctrl+T", "Tools / thinking"],
          ["PgUp/PgDn / Wheel", "Scroll transcript"],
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
    if (modal === "messages") return "Messages";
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
  const restingText =
    route.page === "home"
      ? `${sessions.length} instance${sessions.length === 1 ? "" : "s"}`
      : route.page === "agent"
        ? activeTitle || route.sessionId || "New instance"
        : route.page === "proxy"
          ? `${traces.length} trace${traces.length === 1 ? "" : "s"}`
          : `${evalRuns.length} eval run${evalRuns.length === 1 ? "" : "s"}`;

  const bodyActive = modal === null && !helpOpen;

  return (
    <ThemeContext.Provider value={th}>
      <IconContext.Provider value={iconStyle}>
        <Box flexDirection="column" width={termWidth} height={termHeight}>
          {/* Full-width 1-row top navigation header (clickable tabs/breadcrumb) */}
          <Box
            width={termWidth}
            height={2}
            flexShrink={0}
            paddingX={1}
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
                    {truncateText(activeTitle || route.sessionId || "New instance", Math.max(10, termWidth - 34))}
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
              <Text color={health.status === "ok" ? th.success : th.error}>
                ● {health.status}
                {termWidth >= 60 ? <Text color={th.readOnly}>  •  v{health.version}</Text> : null}
              </Text>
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
                graphicsReason={graphicsReason}
                maxWidth={termWidth}
                isActive={modal === "settings"}
                onPreview={(t, ic, gm) => {
                  setThemeId(t);
                  setIconStyle(ic);
                  setGraphicsMode(gm);
                }}
                onKeep={(t, ic, gm) => {
                  setThemeId(t);
                  setIconStyle(ic);
                  setGraphicsMode(gm);
                  onSavePreferences?.(t, ic, gm);
                  addMessage("reply", "info", "Settings kept");
                  setModal(null);
                }}
                onCancel={(t, ic, gm) => {
                  setThemeId(t);
                  setIconStyle(ic);
                  setGraphicsMode(gm);
                  setModal(null);
                }}
              />
            ) : modal === "messages" ? (
              <MessagesDialog
                entries={statusLog.entries}
                maxWidth={termWidth}
                maxHeight={bodyHeight}
                mouseEvent={mouseEvent}
                isActive={modal === "messages"}
                onClose={() => setModal(null)}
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
                proxyListen={health.proxy_listen}
                lanes={health.lanes}
                version={health.version}
                daemonStatus={health.status}
                graphicsEnabled={graphicsEnabled}
                loading={homeLoading}
                reloading={homeReloading}
                loadError={homeLoadError}
                innerWidth={contentWidth}
                viewportRows={bodyHeight}
                bodyTopRow={3}
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                onFilterFocusChange={setHomeFiltering}
                onOpenSession={openSession}
                onNewInstance={openNewInstance}
                onForkSession={(sid) => onForkSession?.(sid)}
                onStopSession={(ses) => {
                  if (ses.status === "running" || ses.status === "waiting_approval" || ses.status === "queued") {
                    onStopSession?.(ses);
                    addMessage("reply", "info", `Stopped ${ses.session_id}`);
                  } else {
                    addMessage("reply", "info", "Instance is not running");
                  }
                }}
                onDeleteSession={(ses) => {
                  setDeleteTarget(ses);
                  setModal("delete_confirm");
                }}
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
                innerWidth={contentWidth}
                viewportRows={bodyHeight}
                bodyTopRow={3}
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                onFilterFocusChange={setProxyFiltering}
                onSelectTrace={onSelectTrace}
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
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                onRunEval={onRunEval}
                onExportEval={onExportEval}
                onStepPage={stepPage}
                onOpenHelp={() => setHelpOpen(true)}
              />
            ) : (
              <AgentWorkspace
                sessionTitle={activeTitle}
                sessionId={route.sessionId}
                sessions={sessions}
                turns={currentAgentState ? currentAgentState.turns : turns}
                activeThinking={currentAgentState ? currentAgentState.activeThinking : activeThinking}
                activeText={currentAgentState ? currentAgentState.activeText : activeText}
                activeStatus={effectiveStatus}
                activeStartedAtMs={currentAgentState?.activeStartedAtMs}
                activeModel={effectiveModel}
                policyProfile={effectiveProfile}
                steps={currentAgentState ? currentAgentState.steps : steps}
                steers={currentAgentState ? currentAgentState.steers : steers}
                queuedRuns={currentAgentState ? currentAgentState.queuedRuns : queuedRuns}
                models={models}
                workspaceRoot={effectiveSession?.workspace_root ?? workspaceRoot}
                proxyListen={health.proxy_listen}
                pendingApproval={effectiveApproval}
                budgetSummary={currentAgentState ? currentAgentState.budgetSummary : budgetSummary}
                compactedCount={currentAgentState ? currentAgentState.compactedCount : compactedCount}
                viewportRows={bodyHeight}
                innerWidth={contentWidth}
                mouseEvent={mouseEvent}
                isActive={bodyActive}
                clearDraftSignal={clearDraftSignal}
                injectedDraft={currentAgentState?.injectedDraft ?? null}
                onComposerStateChange={handleComposerStateChange}
                onSlashTabConsumed={() => {
                  slashTabConsumedRef.current = true;
                }}
                onSubmitPrompt={(p) => handleSlashOrPrompt(p, route.sessionId)}
                onSteerRun={(msg, mode) => onSteerRun?.(msg, mode, route.sessionId)}
                onPopQueued={() => onPopQueued?.(route.sessionId)}
                onClearQueue={() => onClearQueue?.(route.sessionId)}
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
                onBackHome={() => navigate({ page: "home" })}
                onRequestExit={requestExit}
              />
            )}
          </Box>

          {/* Full-width bottom status bar (clickable ⚠ n, theme, F1 help) */}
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
