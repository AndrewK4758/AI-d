import { Box, Text, useApp, useInput, useStdout } from "ink";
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
import { useRawSpecialKeys } from "./keys.js";
import type { GraphicsMode } from "./kittyGraphics.js";
import { MessagesDialog } from "./MessagesDialog.js";
import { ModelPicker } from "./ModelPicker.js";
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
import { AppStatusBar, ConfirmDialog } from "./ui.js";

export type Route =
  | { page: "home" }
  | { page: "agent"; sessionId?: string }
  | { page: "proxy" }
  | { page: "eval" };

type ModalKind = "palette" | "models" | "settings" | "messages" | "stop_confirm" | "quit_confirm" | null;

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
  initialTheme?: ThemeId;
  initialIconStyle?: IconStyle;
  initialGraphicsMode?: GraphicsMode;
  graphicsSupported?: boolean;
  graphicsReason?: string;
  sessionStates?: Record<string, SessionAgentState>;
  homeLoading?: boolean;
  homeReloading?: boolean;
  homeLoadError?: string;
  onRouteChange?: (route: Route) => void;
  onOpenSession?: (sessionId: string) => void;
  onForkSession?: (sessionId: string) => void;
  onStopSession?: (session: Session) => void;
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
  ["Ctrl+G H", "Instances home"],
  ["Ctrl+G A", "Active instance"],
  ["Ctrl+G P", "Proxy inspector"],
  ["Ctrl+G E", "Evals runner"],
  ["Ctrl+G M", "Messages log"],
  ["Ctrl+G T", "Settings"],
  ["Ctrl+E", "Commands palette"],
  ["Ctrl+M", "Select model"],
  ["Ctrl+N", "New instance"],
  ["Ctrl+Q", "Detach (prompts if draft)"],
  ["F1", "Help for current area"],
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
  initialTheme = "solar-forge",
  initialIconStyle = "plain",
  initialGraphicsMode = "auto",
  graphicsSupported = false,
  graphicsReason = "",
  sessionStates,
  homeLoading = false,
  homeReloading = false,
  homeLoadError = "",
  onRouteChange,
  onOpenSession,
  onForkSession,
  onStopSession,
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
  const [goChordActive, setGoChordActive] = useState(false);
  const [stopTarget, setStopTarget] = useState<Session | null>(null);
  const [clearDraftSignal, setClearDraftSignal] = useState(0);
  const [statusLog, setStatusLog] = useState<StatusLogState>(createStatusLog);
  const [homeFiltering, setHomeFiltering] = useState(false);
  const [proxyFiltering, setProxyFiltering] = useState(false);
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
  const th = getTheme(themeId);
  const tty = stdout as { columns?: number; rows?: number } | undefined;
  const termWidth = Math.max(80, Math.min(tty?.columns ?? 100, 160));
  const termHeight = tty?.rows ?? 32;
  const bodyHeight = Math.max(10, termHeight - 3);
  const innerWidth = Math.max(40, termWidth - 2);

  const addMessage = useCallback(
    (kind: "reply" | "news", severity: "info" | "error", text: string) => {
      if (!text.trim()) return;
      setStatusLog((prev) => pushStatusMessage(prev, kind, severity, text).state);
    },
    [],
  );

  // Sync external status messages from LiveShell / callers into MentalDesk status log.
  useEffect(() => {
    if (!statusMessage) return;
    if (statusMessageSeq === lastExtMsgRef.current.seq && statusMessage === lastExtMsgRef.current.text) {
      return;
    }
    lastExtMsgRef.current = { seq: statusMessageSeq, text: statusMessage };
    const inferredErr =
      statusMessageSeverity === "error" ||
      /fail|error|exceeded/i.test(statusMessage);
    const kind = statusMessageKind ?? (inferredErr ? "news" : "reply");
    addMessage(kind, inferredErr ? "error" : "info", statusMessage);
  }, [statusMessage, statusMessageSeq, statusMessageSeverity, statusMessageKind, addMessage]);

  // 5s timer sweep for replies and info news (error news stays until next key after 5s).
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
    setGoChordActive(false);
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

  const availableCommands: PaletteCommand[] = useMemo(() => {
    const cmds: PaletteCommand[] = [
      { id: "go_home", label: "Go to Instances", keys: "Ctrl+G H" },
      { id: "go_proxy", label: "Go to Proxy", keys: "Ctrl+G P" },
      { id: "go_eval", label: "Go to Evals", keys: "Ctrl+G E" },
      { id: "new_instance", label: "New instance", keys: "Ctrl+N" },
      { id: "select_model", label: "Select model", keys: "Ctrl+M" },
      { id: "open_messages", label: "Messages", keys: "Ctrl+G M" },
      { id: "open_settings", label: "Settings", keys: "Ctrl+G T" },
    ];
    if (route.page === "home") {
      cmds.push({ id: "refresh_sessions", label: "Refresh instances", keys: "R" });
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
    cmds.push({ id: "open_help", label: "Help", keys: "F1" });
    cmds.push({ id: "quit", label: "Detach aid", keys: "Ctrl+Q" });
    return cmds;
  }, [route.page, effectiveStatus, currentAgentState?.queuedRuns, queuedRuns]);

  const runPaletteCommand = useCallback(
    (id: string) => {
      switch (id) {
        case "go_home":
          navigate({ page: "home" });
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
      if (lower === "/home") {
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
      if (lower === "/settings") {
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
      if (lower === "/quit") {
        if (composerStateRef.current.hasDraft) setModal("quit_confirm");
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
      onPopQueued,
      onRefreshModels,
      onSteerRun,
      onSubmitPrompt,
      openMessages,
      openNewInstance,
    ],
  );

  // F1 opens Help from anywhere (including inside dialogs); inside Help it does nothing.
  useRawSpecialKeys({
    isActive: true,
    onF1: () => {
      if (!helpOpen) setHelpOpen(true);
    },
  });

  useInput(
    (input, key) => {
      if (helpOpen) {
        return;
      }

      if (key.ctrl && input === "c") {
        if (route.page === "agent" && composerStateRef.current.hasDraft && !effectiveApproval && modal === null) {
          setClearDraftSignal((n) => n + 1);
          return;
        }
        if (route.page === "agent" && effectiveStatus === "running" && onCancelRun) {
          onCancelRun(route.sessionId);
          return;
        }
        if (composerStateRef.current.hasDraft && modal === null) {
          setModal("quit_confirm");
          return;
        }
        exit();
        return;
      }

      // Active Ctrl+G Go chord swallows next key (does not clear status bar messages).
      if (goChordActive) {
        if (key.escape) {
          setGoChordActive(false);
          return;
        }
        const low = input.toLowerCase();
        setGoChordActive(false);
        if (low === "h") navigate({ page: "home" });
        else if (low === "a") navigate({ page: "agent", sessionId: lastAgentSessionId });
        else if (low === "p") navigate({ page: "proxy" });
        else if (low === "e") navigate({ page: "eval" });
        else if (low === "m") openMessages();
        else if (low === "t") setModal("settings");
        return;
      }

      if (modal !== null) {
        return;
      }

      // Any non-chord keystroke clears replies (and expired error news) per MentalDesk.
      if (!(key.ctrl && input === "g")) {
        setStatusLog((prev) => onStatusKeyPressed(prev));
      }

      if (key.ctrl && input === "g") {
        setGoChordActive(true);
        return;
      }
      if (key.ctrl && input === "e") {
        setModal("palette");
        return;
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
      if (key.ctrl && input === "q") {
        if (composerStateRef.current.hasDraft) setModal("quit_confirm");
        else exit();
        return;
      }

      if (slashTabConsumedRef.current) {
        slashTabConsumedRef.current = false;
      }
    },
    { isActive: true },
  );

  // Help content reflects EITHER the open dialog (single column) OR Everywhere + current screen.
  const helpSpec = (() => {
    if (modal === "palette") {
      return {
        dialogMode: true,
        areaTitle: "Commands",
        areaEntries: [
          ["Type", "Filter by CamelHumps"],
          ["Up/Down", "Move selection"],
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
          ["Up/Down", "Move selection"],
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
          ["Left/Right", "Preview icon style"],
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
          ["Up/Down", "Move selection"],
          ["Esc", "Close"],
        ] as Array<[string, string]>,
      };
    }
    if (modal === "stop_confirm" || modal === "quit_confirm") {
      return {
        dialogMode: true,
        areaTitle: modal === "stop_confirm" ? "Stop instance" : "Unsaved draft",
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
          ["Up/Down j/k", "Select instance"],
          ["PgUp/PgDn", "Scroll page"],
          ["Enter", "Open instance"],
          ["N", "New instance"],
          ["F", "Fork instance"],
          ["X", "Stop running instance"],
          ["Ctrl+F /", "Filter list"],
          ["R", "Refresh"],
        ] as Array<[string, string]>,
      };
    }
    if (route.page === "agent") {
      return {
        dialogMode: false,
        areaTitle: "Instance",
        areaEntries: [
          ["Enter", "Send prompt"],
          ["Shift+Tab", "Cycle autonomy mode"],
          ["Ctrl+R", "Send mode: queue/steer/now"],
          ["Ctrl+S", "Inject steer now"],
          ["Ctrl+K", "Pop queued / kill line"],
          ["Ctrl+O", "Expand / fold tool calls"],
          ["Ctrl+T", "Toggle thinking"],
          ["PgUp/PgDn", "Scroll transcript"],
          ["Esc", "Stop / blur / back home"],
        ] as Array<[string, string]>,
      };
    }
    if (route.page === "proxy") {
      return {
        dialogMode: false,
        areaTitle: "Proxy",
        areaEntries: [
          ["Up/Down j/k", "Select trace"],
          ["Ctrl+F /", "Filter traces"],
          ["c", "Save cassette"],
          ["r", "Replay trace"],
        ] as Array<[string, string]>,
      };
    }
    return {
      dialogMode: false,
      areaTitle: "Evals",
      areaEntries: [
        ["Up/Down j/k", "Select model row"],
        ["Enter", "Toggle failing diffs"],
        ["f", "Filter failing only"],
        ["R", "Run replay suite"],
        ["e", "Export report JSON"],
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
    if (modal === "quit_confirm") return "Confirm";
    if (route.page === "home") return homeFiltering ? "Filter" : "Instances";
    if (route.page === "proxy") return proxyFiltering ? "Filter" : "Proxy";
    if (route.page === "eval") return "Evals";
    if (effectiveApproval) return "Approval";
    return composerTyping ? "Composer" : "Instance";
  })();

  const activeEntry = activeStatusEntry(statusLog);
  const restingText =
    route.page === "home"
      ? `${sessions.length} instance${sessions.length === 1 ? "" : "s"}`
      : route.page === "agent"
        ? activeTitle || "New instance"
        : route.page === "proxy"
          ? `${traces.length} trace${traces.length === 1 ? "" : "s"}`
          : `${evalRuns.length} eval run${evalRuns.length === 1 ? "" : "s"}`;

  const bodyActive = modal === null && !helpOpen && !goChordActive;

  return (
    <ThemeContext.Provider value={th}>
      <IconContext.Provider value={iconStyle}>
        <Box flexDirection="column" width={termWidth} height={termHeight}>
          {/* 1-row frameless top navigation header */}
          <Box
            width={termWidth}
            paddingX={1}
            justifyContent="space-between"
            borderStyle="single"
            borderBottom
            borderTop={false}
            borderLeft={false}
            borderRight={false}
            borderColor={th.border}
          >
            <Box gap={2}>
              <Text bold color={th.gold}>
                {iconGlyph("brand", iconStyle)}AI-d
              </Text>
              {route.page === "agent" ? (
                <Text>
                  <Text color={th.readOnly}>Instances</Text>
                  <Text color={th.muted}> › </Text>
                  <Text color={th.text} bold>
                    {truncateText(activeTitle || route.sessionId || "New instance", 36)}
                  </Text>
                </Text>
              ) : (
                <>
                  <Text color={route.page === "home" ? th.gold : th.readOnly} bold={route.page === "home"}>
                    Instances
                  </Text>
                  <Text color={route.page === "proxy" ? th.gold : th.readOnly} bold={route.page === "proxy"}>
                    Proxy{traces.length > 0 ? ` (${traces.length})` : ""}
                  </Text>
                  <Text color={route.page === "eval" ? th.gold : th.readOnly} bold={route.page === "eval"}>
                    Evals
                  </Text>
                </>
              )}
            </Box>
            <Text color={health.status === "ok" ? th.success : th.error}>
              ● {health.status}
              <Text color={th.readOnly}>  •  v{health.version}</Text>
            </Text>
          </Box>

          {/* Main full-screen routed page OR centered modal overlay */}
          <Box
            flexGrow={1}
            flexDirection="column"
            paddingX={1}
            paddingY={0}
            justifyContent={modal !== null || helpOpen ? "center" : "flex-start"}
            alignItems={modal !== null || helpOpen ? "center" : "flex-start"}
            width={termWidth}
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
                isActive={modal === "palette"}
                onRun={runPaletteCommand}
                onClose={() => setModal(null)}
              />
            ) : modal === "models" ? (
              <ModelPicker
                models={models}
                activeModel={effectiveModel}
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
                isActive={modal === "messages"}
                onClose={() => setModal(null)}
              />
            ) : modal === "stop_confirm" && stopTarget ? (
              <ConfirmDialog
                title="Stop instance"
                lines={[
                  `Stop "${truncateText(stopTarget.title || stopTarget.last_prompt || stopTarget.session_id, 52)}"?`,
                  "The active run will be cancelled. Completed turns stay saved.",
                ]}
                actions={[
                  { id: "stop", label: "Ctrl+Enter Stop", variant: "danger", isConfirm: true },
                  { id: "cancel", label: "Esc Cancel", variant: "secondary", isCancel: true },
                ]}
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
            ) : modal === "quit_confirm" ? (
              <ConfirmDialog
                title="Unsaved draft"
                lines={[
                  "You have unsent text in the composer.",
                  "Discard it and detach? Running daemon jobs keep running.",
                ]}
                actions={[
                  { id: "discard", label: "Ctrl+Enter Discard", variant: "danger", isConfirm: true },
                  { id: "stay", label: "Esc Keep writing", variant: "secondary", isCancel: true },
                ]}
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
                traces={traces}
                graphicsEnabled={graphicsEnabled}
                loading={homeLoading}
                reloading={homeReloading}
                loadError={homeLoadError}
                innerWidth={innerWidth}
                viewportRows={bodyHeight}
                isActive={bodyActive}
                onFilterFocusChange={setHomeFiltering}
                onOpenSession={openSession}
                onNewInstance={openNewInstance}
                onForkSession={(sid) => onForkSession?.(sid)}
                onRequestStopSession={(ses) => {
                  if (ses.status === "running" || ses.status === "waiting_approval" || ses.status === "queued") {
                    setStopTarget(ses);
                    setModal("stop_confirm");
                  } else {
                    addMessage("reply", "info", "Instance is not running");
                  }
                }}
                onRefresh={() => onRefreshSessions?.()}
              />
            ) : route.page === "proxy" ? (
              <ProxyInspector
                proxyListen={health.proxy_listen}
                lanes={health.lanes}
                traces={traces}
                selectedDetail={selectedTraceDetail}
                innerWidth={innerWidth}
                viewportRows={bodyHeight}
                isActive={bodyActive}
                onFilterFocusChange={setProxyFiltering}
                onSelectTrace={onSelectTrace}
                onSaveCassette={onSaveCassette}
                onReplay={onReplayTrace}
              />
            ) : route.page === "eval" ? (
              <EvalRunner
                runs={evalRuns}
                activeDetail={activeEvalDetail}
                innerWidth={innerWidth}
                viewportRows={bodyHeight}
                isActive={bodyActive}
                onRunEval={onRunEval}
                onExportEval={onExportEval}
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
                viewportRows={Math.max(8, bodyHeight - 4)}
                innerWidth={innerWidth}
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
              />
            )}
          </Box>

          {/* MentalDesk full-width bottom status bar */}
          <AppStatusBar
            width={termWidth}
            focusRegion={focusRegion}
            chordText={goChordActive ? "Ctrl+G…  (H home · A agent · P proxy · E evals · M messages · T settings)" : ""}
            messageText={activeEntry?.text ?? ""}
            messageSeverity={activeEntry?.severity ?? "info"}
            restingText={restingText}
            unreadErrors={unreadErrorCount(statusLog)}
            themeName={th.name}
          />
        </Box>
      </IconContext.Provider>
    </ThemeContext.Provider>
  );
}
