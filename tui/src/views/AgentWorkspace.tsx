import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type {
  ApprovalRequest,
  RunSummary,
  SteerRecord,
  StepItem,
} from "../client/uds-client.js";
import type { TranscriptViewMode } from "../client/ui-store.js";
import { normalizePastedText, readClipboard } from "./clipboard.js";
import { isAltC, isAltE, isCtrlEnterKey, isNewlineKey, usePasteListener, useRawSpecialKeys } from "./keys.js";
import { renderMarkdownLines } from "./MarkdownText.js";
import { drainMouseEvents, isMouseSequence, type TaggedMouseEvent } from "./mouse.js";
import { formatJsonPreview, proseMeasure, wrapText } from "./textFormat.js";
import {
  deriveAppSchemes,
  iconGlyph,
  progressBar,
  truncateText,
  useIcons,
  useTheme,
} from "./theme.js";
import { formatRunning } from "./times.js";
import {
  AlertBlock,
  AppButton,
  IDLE_SCROLLBAR_DRAG,
  InlineSpinner,
  PaintedInput,
  ScrollRail,
  countPaintedInputLines,
  handleScrollbarMouseEvent,
  type ScrollbarDragState,
} from "./ui.js";

export type PolicyProfile = "default-strict" | "auto-edit" | "plan-readonly";
export type ComposerSendMode = "queue" | "steer" | "interrupt";

export interface TurnItem {
  id: string;
  role: "user" | "assistant" | "tool";
  text: string;
  thinking?: string;
  toolName?: string;
  toolArgs?: string;
  toolStatus?: string;
  createdAtMs?: number;
}

export interface QueuedRunView {
  run_id: string;
  prompt: string;
  queue_position: number;
}

export interface ComposerState {
  typing: boolean;
  slashCompleting: boolean;
  hasDraft: boolean;
}

export interface AgentWorkspaceProps {
  turns: TurnItem[];
  activeThinking: string;
  activeText: string;
  activeStatus: string;
  activeStartedAtMs?: number;
  steps?: StepItem[];
  steers?: SteerRecord[];
  queuedRuns?: QueuedRunView[];
  pendingApproval: ApprovalRequest | null;
  viewportRows?: number;
  innerWidth?: number;
  bodyTopRow?: number;
  railCol?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  transcriptMode?: TranscriptViewMode;
  thoughtsToggleSignal?: number;
  clearDraftSignal?: number;
  injectedDraft?: { seq: number; text: string } | null;
  onChangeTranscriptMode?: (mode: TranscriptViewMode) => void;
  onDisplayFlagsChange?: (flags: { showThinking: boolean; toolVerbose: boolean }) => void;
  onComposerStateChange?: (state: ComposerState) => void;
  onSlashTabConsumed?: () => void;
  onSubmitPrompt?: (prompt: string) => void;
  onSteerRun?: (message: string, mode: "inject" | "interrupt") => void;
  onPopQueued?: () => QueuedRunView | string | void;
  onCyclePolicyProfile?: () => void;
  onCancelRun?: () => void;
  onDecideApproval?: (approvalId: string, decision: "approve_once" | "approve_session" | "deny") => void;
  onOpenModelPicker?: () => void;
  onOpenHelp?: () => void;
  onCopy?: (target: "last" | "code" | "all" | "draft", draft: string) => void;
  onRequestPaste?: () => Promise<string | null>;
  onBackHome?: () => void;
  onRequestExit?: () => void;
}

const SLASH_COMMANDS: Array<{ cmd: string; desc: string; complete: string }> = [
  { cmd: "/agents", desc: "Open Instances list", complete: "/agents" },
  { cmd: "/home", desc: "Return to Instances list", complete: "/home" },
  { cmd: "/rename", desc: "Rename session (or /rename auto)", complete: "/rename " },
  { cmd: "/copy", desc: "Copy last reply (/copy code | all | draft)", complete: "/copy" },
  { cmd: "/paste", desc: "Paste clipboard into prompt", complete: "/paste" },
  { cmd: "/steer", desc: "Inject steering into active run", complete: "/steer " },
  { cmd: "/now", desc: "Interrupt turn & redirect run", complete: "/now " },
  { cmd: "/queue", desc: "Enqueue follow-up run", complete: "/queue " },
  { cmd: "/pop", desc: "Pop latest queued prompt to edit", complete: "/pop" },
  { cmd: "/clearqueue", desc: "Cancel all queued runs", complete: "/clearqueue" },
  { cmd: "/model", desc: "Switch active model", complete: "/model " },
  { cmd: "/models", desc: "Open model picker", complete: "/models" },
  { cmd: "/mode", desc: "strict | auto-edit | plan", complete: "/mode " },
  { cmd: "/branch", desc: "Fork current instance", complete: "/branch" },
  { cmd: "/fork", desc: "Fork current instance", complete: "/fork" },
  { cmd: "/proxy", desc: "Open Proxy screen", complete: "/proxy" },
  { cmd: "/eval", desc: "Open Evals screen", complete: "/eval" },
  { cmd: "/config", desc: "Open Settings dialog", complete: "/config" },
  { cmd: "/settings", desc: "Open Settings dialog", complete: "/settings" },
  { cmd: "/messages", desc: "Open Messages log", complete: "/messages" },
  { cmd: "/new", desc: "Start a new instance", complete: "/new" },
  { cmd: "/clear", desc: "Clear visible transcript", complete: "/clear" },
  { cmd: "/help", desc: "Show shortcuts & mouse", complete: "/help" },
  { cmd: "/compact", desc: "Compact context (/compact [focus])", complete: "/compact" },
  { cmd: "/export", desc: "Export scrubbed session JSON (/export [path])", complete: "/export" },
  { cmd: "/autocompact", desc: "Auto-compact (on | off | 75%)", complete: "/autocompact " },
  { cmd: "/params", desc: "Model & context settings", complete: "/params" },
  { cmd: "/set", desc: "Set param (/set temp 0.3 | default)", complete: "/set " },
  { cmd: "/mcp", desc: "Manage MCP servers (/mcp add|test|rm)", complete: "/mcp" },
  { cmd: "/jetbrains", desc: "Discover/connect JetBrains IDE", complete: "/jetbrains" },
  { cmd: "/workspace", desc: "Switch workspace or open dirs modal", complete: "/workspace " },
  { cmd: "/cd", desc: "Change session primary workspace", complete: "/cd " },
  { cmd: "/dirs", desc: "Manage workspace & context dirs", complete: "/dirs" },
  { cmd: "/context", desc: "Manage context dirs (/context add|rm)", complete: "/context" },
  { cmd: "/add-dir", desc: "Add dir to context & sandbox [ro|rw]", complete: "/add-dir " },
  { cmd: "/rm-dir", desc: "Remove dir from context & sandbox", complete: "/rm-dir " },
  { cmd: "/view", desc: "Transcript mode (/view compact | expanded)", complete: "/view " },
  { cmd: "/expand", desc: "Expand all thoughts & tool turns", complete: "/expand" },
  { cmd: "/collapse", desc: "Compact thoughts & tool turns", complete: "/collapse" },
  { cmd: "/thoughts", desc: "Toggle model thoughts display", complete: "/thoughts" },
  { cmd: "/detach", desc: "Detach (daemon keeps running)", complete: "/detach" },
  { cmd: "/exit", desc: "Detach TUI", complete: "/exit" },
  { cmd: "/quit", desc: "Detach TUI", complete: "/quit" },
];

const SEND_MODES: ComposerSendMode[] = ["queue", "steer", "interrupt"];
const MAX_EXPANDED_THOUGHT_LINES = 200;

function formatThoughtMeta(thinking: string): string {
  const chars = thinking.length;
  const charLabel = chars >= 1000 ? `${(chars / 1000).toFixed(1)}k chars` : `${chars} chars`;
  const lines = thinking.split("\n").length;
  return `${charLabel} · ${lines} ${lines === 1 ? "line" : "lines"}`;
}

function thoughtTailPreview(thinking: string, maxW: number): string {
  if (maxW <= 4) return "";
  const lines = thinking.split("\n");
  for (let i = lines.length - 1; i >= 0; i--) {
    const trimmed = lines[i]!.trim();
    if (trimmed) return truncateText(trimmed, maxW);
  }
  return "";
}

function formatTurnClock(ms?: number): string {
  if (!ms || ms <= 0) return "";
  const d = new Date(ms);
  if (!Number.isFinite(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function parseToolDetail(item: TurnItem): {
  isResult: boolean;
  name: string;
  rawName: string;
  tier: string;
  status: string;
  body: string;
} {
  const arrowIdx = item.text.indexOf(" -> ");
  if (arrowIdx >= 0) {
    const rawName = item.toolName || item.text.slice(0, arrowIdx).trim();
    const rest = item.text.slice(arrowIdx + 4);
    const colonIdx = rest.indexOf(": ");
    const status = item.toolStatus || (colonIdx >= 0 ? rest.slice(0, colonIdx) : rest).trim();
    const summary = colonIdx >= 0 ? rest.slice(colonIdx + 2) : "";
    return {
      isResult: true,
      name: prettyToolName(rawName),
      rawName,
      tier: "",
      status,
      body: summary,
    };
  }
  const spIdx = item.text.indexOf(" ");
  const rawName = item.toolName || (spIdx >= 0 ? item.text.slice(0, spIdx) : item.text);
  let tier = "";
  const brOpen = item.text.indexOf(" [");
  const brClose = item.text.indexOf("] ");
  if (brOpen >= 0 && brClose > brOpen) {
    tier = item.text.slice(brOpen + 2, brClose);
  }
  const body =
    item.toolArgs !== undefined
      ? item.toolArgs
      : brClose >= 0
        ? item.text.slice(brClose + 2)
        : spIdx >= 0
          ? item.text.slice(spIdx + 1)
          : "";
  return {
    isResult: false,
    name: prettyToolName(rawName),
    rawName,
    tier,
    status: item.toolStatus || "",
    body,
  };
}

function prettyToolName(raw: string): string {
  switch (raw) {
    case "fs_read":
    case "fs.read":
      return "Read";
    case "fs_glob":
    case "fs.glob":
      return "Glob";
    case "fs_search":
    case "fs.search":
      return "Search";
    case "fs_edit":
    case "fs.edit":
    case "fs_write":
    case "fs.write":
      return "Edit";
    case "shell_exec":
    case "shell.exec":
      return "Shell";
    case "web_search":
    case "web.search":
      return "WebSearch";
    case "web_fetch":
    case "web.fetch":
      return "WebFetch";
    case "artifact_read":
      return "Artifact";
    case "memory_search":
      return "Memory";
    case "update_steps":
      return "Steps";
    default:
      return raw;
  }
}

function summarizeToolArgs(rawArgs: string): string {
  try {
    const obj = JSON.parse(rawArgs) as Record<string, unknown>;
    if (typeof obj.path === "string") return obj.path;
    if (typeof obj.command === "string") return truncateText(obj.command, 44);
    if (typeof obj.pattern === "string") return obj.pattern;
    if (typeof obj.query === "string") return truncateText(obj.query, 44);
    if (typeof obj.url === "string") return truncateText(obj.url, 48);
    if (typeof obj.file_name === "string") return obj.file_name;
    if (Array.isArray(obj.steps)) return `${obj.steps.length} steps`;
  } catch {
    // Non-JSON summary.
  }
  return truncateText(rawArgs, 48);
}

interface DisplayEntry {
  key: string;
  kind: "user" | "assistant" | "tool_single" | "tool_folded" | "tool_failed";
  item?: TurnItem;
  label?: string;
  extraCount?: number;
  estimatedRows: number;
}

function buildDisplayEntries(turns: TurnItem[], expanded: boolean): DisplayEntry[] {
  const out: DisplayEntry[] = [];
  let i = 0;

  const parseTool = (item: TurnItem) => {
    const arrowIdx = item.text.indexOf(" -> ");
    if (arrowIdx >= 0) {
      const toolName = item.text.slice(0, arrowIdx).trim();
      const rest = item.text.slice(arrowIdx + 4);
      const colonIdx = rest.indexOf(": ");
      const status = colonIdx >= 0 ? rest.slice(0, colonIdx) : rest;
      const summary = colonIdx >= 0 ? rest.slice(colonIdx + 2) : "";
      return { isResult: true, name: prettyToolName(toolName), status, summary };
    }
    const spIdx = item.text.indexOf(" ");
    const rawName = spIdx >= 0 ? item.text.slice(0, spIdx) : item.text;
    const brClose = item.text.indexOf("] ");
    const rawArgs = brClose >= 0 ? item.text.slice(brClose + 2) : spIdx >= 0 ? item.text.slice(spIdx + 1) : "";
    return { isResult: false, name: prettyToolName(rawName), status: "ok", summary: rawArgs };
  };

  while (i < turns.length) {
    const item = turns[i]!;
    if (item.role !== "tool") {
      out.push({ key: item.id, kind: item.role, item, estimatedRows: 1 });
      i++;
      continue;
    }

    if (expanded) {
      out.push({ key: item.id, kind: "tool_single", item, estimatedRows: 1 });
      i++;
      continue;
    }

    const run: TurnItem[] = [];
    while (i < turns.length && turns[i]!.role === "tool") {
      run.push(turns[i]!);
      i++;
    }
    const okCalls: string[] = [];
    const failedRows: DisplayEntry[] = [];
    for (const t of run) {
      const parsed = parseTool(t);
      if (parsed.isResult && parsed.status !== "ok") {
        failedRows.push({
          key: t.id,
          kind: "tool_failed",
          label: `${parsed.name} (failed)${parsed.summary ? `: ${truncateText(parsed.summary, 42)}` : ""}`,
          estimatedRows: 1,
        });
      } else if (!parsed.isResult) {
        okCalls.push(`${parsed.name}(${summarizeToolArgs(parsed.summary)})`);
      } else if (okCalls.length === 0) {
        okCalls.push(`${parsed.name}: ${truncateText(parsed.summary || parsed.status, 40)}`);
      }
    }
    if (okCalls.length > 0) {
      out.push({
        key: `tg_${run[0]!.id}`,
        kind: "tool_folded",
        label: okCalls[okCalls.length - 1]!,
        extraCount: Math.max(0, okCalls.length - 1),
        estimatedRows: 1,
      });
    }
    out.push(...failedRows);
  }
  return out;
}

function prevWordIndex(text: string, cursor: number): number {
  let i = Math.max(0, cursor);
  while (i > 0 && /\s/.test(text[i - 1]!)) i--;
  while (i > 0 && !/\s/.test(text[i - 1]!)) i--;
  return i;
}

function nextWordIndex(text: string, cursor: number): number {
  let i = Math.max(0, cursor);
  while (i < text.length && !/\s/.test(text[i]!)) i++;
  while (i < text.length && /\s/.test(text[i]!)) i++;
  return i;
}

function lineStartIndex(text: string, cursor: number): number {
  const prevNl = text.lastIndexOf("\n", Math.max(0, cursor - 1));
  return prevNl === -1 ? 0 : prevNl + 1;
}

function lineEndIndex(text: string, cursor: number): number {
  const nextNl = text.indexOf("\n", cursor);
  return nextNl === -1 ? text.length : nextNl;
}

export function AgentWorkspace({
  turns,
  activeThinking,
  activeText,
  activeStatus,
  activeStartedAtMs = 0,
  steps = [],
  steers = [],
  queuedRuns = [],
  pendingApproval,
  viewportRows = 22,
  innerWidth = 92,
  bodyTopRow = 3,
  railCol = innerWidth,
  mouseEvent = null,
  isActive,
  transcriptMode = "compact",
  thoughtsToggleSignal = 0,
  clearDraftSignal = 0,
  injectedDraft = null,
  onChangeTranscriptMode,
  onDisplayFlagsChange,
  onComposerStateChange,
  onSlashTabConsumed,
  onSubmitPrompt,
  onSteerRun,
  onPopQueued,
  onCyclePolicyProfile,
  onCancelRun,
  onDecideApproval,
  onOpenModelPicker,
  onOpenHelp,
  onCopy,
  onRequestPaste,
  onBackHome,
  onRequestExit,
}: AgentWorkspaceProps): React.ReactElement {
  const th = useTheme();
  const appSchemes = deriveAppSchemes(th);
  const icons = useIcons();

  const [showThinking, setShowThinking] = useState(transcriptMode === "expanded");
  const [toolVerbose, setToolVerbose] = useState(transcriptMode === "expanded");
  const lastTranscriptModeRef = useRef<TranscriptViewMode>(transcriptMode);
  const lastThoughtsSignalRef = useRef<number>(thoughtsToggleSignal);
  const [showFullDiff, setShowFullDiff] = useState(false);
  const [approvalFocus, setApprovalFocus] = useState(2); // 0: Allow once, 1: Allow session, 2: Deny
  const [approvalAlert, setApprovalAlert] = useState("");
  const [typing, setTyping] = useState(true);
  const [sendMode, setSendMode] = useState<ComposerSendMode>("queue");
  const [draft, setDraft] = useState("");
  const [cursor, setCursor] = useState(0);
  const [slashIdx, setSlashIdx] = useState(0);
  const undoStackRef = useRef<Array<{ draft: string; cursor: number }>>([]);
  const [history, setHistory] = useState<string[]>([]);
  const [historyIdx, setHistoryIdx] = useState(-1);
  const savedDraftRef = useRef("");
  const [scrollOffset, setScrollOffset] = useState(0);
  const scrollMetaRef = useRef({
    maxScroll: 0,
    pageStep: 6,
    totalRows: 0,
    viewportRows: 2,
    scrollTop: 0,
  });
  const scrollbarDragRef = useRef<ScrollbarDragState>(IDLE_SCROLLBAR_DRAG);
  const [draggingScrollbar, setDraggingScrollbar] = useState(false);
  const [nowMs, setNowMs] = useState(() => Date.now());
  const localRunStartRef = useRef<number>(Date.now());
  const lastClearSignalRef = useRef(clearDraftSignal);
  const lastInjectedSeqRef = useRef<number>(-1);
  const lastMouseSeqRef = useRef(mouseEvent?.seq ?? -1);

  useEffect(() => {
    if (transcriptMode !== lastTranscriptModeRef.current) {
      lastTranscriptModeRef.current = transcriptMode;
      const expanded = transcriptMode === "expanded";
      setShowThinking(expanded);
      setToolVerbose(expanded);
    }
  }, [transcriptMode]);

  useEffect(() => {
    if (thoughtsToggleSignal !== lastThoughtsSignalRef.current) {
      lastThoughtsSignalRef.current = thoughtsToggleSignal;
      setShowThinking((v) => !v);
    }
  }, [thoughtsToggleSignal]);

  useEffect(() => {
    onDisplayFlagsChange?.({ showThinking, toolVerbose });
  }, [showThinking, toolVerbose, onDisplayFlagsChange]);

  useEffect(() => {
    if (pendingApproval) {
      setApprovalFocus(2);
      setApprovalAlert("");
    }
  }, [pendingApproval?.approval_id]);

  useEffect(() => {
    if (activeStatus !== "running") return;
    localRunStartRef.current = activeStartedAtMs > 0 ? activeStartedAtMs : Date.now();
    setNowMs(Date.now());
    const timer = setInterval(() => setNowMs(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [activeStatus, activeStartedAtMs]);

  const slashMatches = useMemo(() => {
    if (!draft.startsWith("/") || draft.includes("\n")) return [];
    const first = draft.split(/\s+/)[0] ?? "";
    if (draft.includes(" ")) return [];
    return SLASH_COMMANDS.filter((c) => c.cmd.startsWith(first.toLowerCase()));
  }, [draft]);

  const slashCompleting =
    typing && !pendingApproval && slashMatches.length > 0 && draft.startsWith("/") && !draft.includes(" ");
  const clampedSlashIdx = slashMatches.length === 0 ? 0 : Math.min(slashIdx, slashMatches.length - 1);

  useEffect(() => {
    setSlashIdx(0);
  }, [draft]);

  useEffect(() => {
    if (clearDraftSignal !== lastClearSignalRef.current) {
      lastClearSignalRef.current = clearDraftSignal;
      undoStackRef.current.push({ draft, cursor });
      setDraft("");
      setCursor(0);
      setHistoryIdx(-1);
      onComposerStateChange?.({ typing, slashCompleting: false, hasDraft: false });
    }
  }, [clearDraftSignal, typing, draft, cursor, onComposerStateChange]);

  useEffect(() => {
    if (injectedDraft && injectedDraft.seq !== lastInjectedSeqRef.current) {
      lastInjectedSeqRef.current = injectedDraft.seq;
      setDraft(injectedDraft.text);
      setCursor(injectedDraft.text.length);
      setTyping(true);
    }
  }, [injectedDraft]);

  useEffect(() => {
    onComposerStateChange?.({
      typing: typing && !pendingApproval,
      slashCompleting,
      hasDraft: draft.length > 0,
    });
  }, [typing, pendingApproval, slashCompleting, draft.length, onComposerStateChange]);

  const displayEntries = useMemo(
    () => buildDisplayEntries(turns, toolVerbose),
    [turns, toolVerbose],
  );

  // Mouse scrollbar click/drag + wheel scrolling + click-to-focus composer
  useEffect(() => {
    if (!isActive) {
      if (mouseEvent && mouseEvent.seq > lastMouseSeqRef.current) {
        lastMouseSeqRef.current = mouseEvent.seq;
      }
      if (scrollbarDragRef.current.active) {
        scrollbarDragRef.current = IDLE_SCROLLBAR_DRAG;
        setDraggingScrollbar(false);
      }
      return;
    }
    const events = drainMouseEvents(mouseEvent, lastMouseSeqRef);
    if (events.length === 0) return;

    const maxScroll = scrollMetaRef.current.maxScroll;
    let curScrollTop = scrollMetaRef.current.scrollTop;
    let nextScrollOffset: number | null = null;
    let shouldFocusTyping = false;

    for (const ev of events) {
      const sb = handleScrollbarMouseEvent(ev, scrollbarDragRef.current, {
        railCol,
        railTopRow: bodyTopRow + 1,
        totalRows: scrollMetaRef.current.totalRows,
        viewportRows: scrollMetaRef.current.viewportRows,
        scrollTop: curScrollTop,
      });
      if (sb.nextDrag.active !== scrollbarDragRef.current.active) {
        setDraggingScrollbar(sb.nextDrag.active);
      }
      scrollbarDragRef.current = sb.nextDrag;
      if (sb.handled) {
        if (sb.nextScrollTop !== undefined) {
          curScrollTop = sb.nextScrollTop;
          nextScrollOffset = Math.max(0, maxScroll - curScrollTop);
        }
        continue;
      }
      if (ev.kind === "wheel_up") {
        curScrollTop = Math.max(0, curScrollTop - 3);
        nextScrollOffset = Math.max(0, maxScroll - curScrollTop);
      } else if (ev.kind === "wheel_down") {
        curScrollTop = Math.min(maxScroll, curScrollTop + 3);
        nextScrollOffset = Math.max(0, maxScroll - curScrollTop);
      } else if (ev.kind === "press" && ev.button === "left" && !pendingApproval && !typing) {
        shouldFocusTyping = true;
      }
    }

    if (nextScrollOffset !== null) {
      setScrollOffset(nextScrollOffset);
    }
    if (shouldFocusTyping) {
      setTyping(true);
    }
  }, [isActive, mouseEvent, pendingApproval, typing, railCol, bodyTopRow]);

  const pushUndo = () => {
    const stk = undoStackRef.current;
    stk.push({ draft, cursor });
    if (stk.length > 40) stk.shift();
  };

  const setDraftAndCursor = (nextDraft: string, nextCursor: number, recordUndo = true) => {
    if (recordUndo && nextDraft !== draft) pushUndo();
    const clamped = Math.max(0, Math.min(nextDraft.length, nextCursor));
    const nextSlash =
      typing &&
      !pendingApproval &&
      nextDraft.startsWith("/") &&
      !nextDraft.includes(" ") &&
      !nextDraft.includes("\n") &&
      SLASH_COMMANDS.some((c) => c.cmd.startsWith(nextDraft.toLowerCase()));
    onComposerStateChange?.({
      typing: typing && !pendingApproval,
      slashCompleting: nextSlash,
      hasDraft: nextDraft.length > 0,
    });
    setDraft(nextDraft);
    setCursor(clamped);
  };

  usePasteListener(isActive && typing && !pendingApproval, (raw) => {
    const clean = normalizePastedText(raw);
    if (!clean) return;
    setDraftAndCursor(draft.slice(0, cursor) + clean + draft.slice(cursor), cursor + clean.length);
  });

  const handlePasteFromClipboard = () => {
    const reader = onRequestPaste ?? readClipboard;
    reader()
      .then((clip) => {
        if (!clip) return;
        const clean = normalizePastedText(clip);
        if (!clean) return;
        setDraftAndCursor(draft.slice(0, cursor) + clean + draft.slice(cursor), cursor + clean.length);
      })
      .catch(() => {});
  };

  const triggerApprovalAction = (idx: number) => {
    if (!pendingApproval || !onDecideApproval) return;
    if (idx === 0) onDecideApproval(pendingApproval.approval_id, "approve_once");
    else if (idx === 1) onDecideApproval(pendingApproval.approval_id, "approve_session");
    else onDecideApproval(pendingApproval.approval_id, "deny");
  };

  useRawSpecialKeys({
    isActive: isActive && Boolean(pendingApproval),
    onCtrlEnter: () => triggerApprovalAction(0),
  });

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;

      // Antigravity tool confirmation keys + safe button focus (starts on Deny, Enter ignored).
      if (pendingApproval) {
        if (key.escape || input === "n" || input === "2") {
          triggerApprovalAction(2);
          return;
        }
        if (isCtrlEnterKey(input, key) || (key.ctrl && input === "k") || input === "y" || input === "1") {
          triggerApprovalAction(0);
          return;
        }
        if (key.return) {
          return;
        }
        if (key.leftArrow || (key.tab && key.shift)) {
          setApprovalFocus((f) => (f + 2) % 3);
          return;
        }
        if (key.rightArrow || key.tab) {
          setApprovalFocus((f) => (f + 1) % 3);
          return;
        }
        if (input === " ") {
          triggerApprovalAction(approvalFocus);
          return;
        }
        const low = input.toLowerCase();
        if (low === "s" || low === "a") triggerApprovalAction(1);
        else if (low === "i") setShowFullDiff((v) => !v);
        return;
      }

      // Stop an in-flight run on Esc whether the composer is focused or unfocused.
      if (key.escape && activeStatus === "running" && onCancelRun) {
        onCancelRun();
        return;
      }

      const toggleTranscriptExpand = () => {
        const expandNext = !(showThinking && toolVerbose);
        setShowThinking(expandNext);
        setToolVerbose(expandNext);
        const nextMode: TranscriptViewMode = expandNext ? "expanded" : "compact";
        lastTranscriptModeRef.current = nextMode;
        onChangeTranscriptMode?.(nextMode);
      };

      // Antigravity global prompt/view shortcuts
      if (isAltC(input, key) || (key.ctrl && input === "y")) {
        onCopy?.("last", draft);
        return;
      }
      if (key.ctrl && input === "t") {
        setShowThinking((v) => !v);
        return;
      }
      if ((key.ctrl && input === "o") || isAltE(input, key)) {
        toggleTranscriptExpand();
        return;
      }
      if (key.meta && input.toLowerCase() === "m") {
        setSendMode((m) => SEND_MODES[(SEND_MODES.indexOf(m) + 1) % SEND_MODES.length]!);
        return;
      }
      if (key.ctrl && input === "k" && queuedRuns.length > 0 && onPopQueued) {
        const popped = onPopQueued();
        if (typeof popped === "string" && popped) {
          setDraftAndCursor(popped, popped.length);
        } else if (popped && typeof popped === "object" && "prompt" in popped) {
          setDraftAndCursor(popped.prompt, popped.prompt.length);
        }
        return;
      }
      if (key.tab && key.shift && onCyclePolicyProfile) {
        onCyclePolicyProfile();
        return;
      }
      if (key.pageUp || (key.upArrow && key.shift)) {
        const step = key.shift
          ? Math.max(1, Math.floor(scrollMetaRef.current.pageStep / 2))
          : scrollMetaRef.current.pageStep;
        setScrollOffset((o) => Math.min(scrollMetaRef.current.maxScroll, o + step));
        return;
      }
      if (key.pageDown || (key.downArrow && key.shift)) {
        const step = key.shift
          ? Math.max(1, Math.floor(scrollMetaRef.current.pageStep / 2))
          : scrollMetaRef.current.pageStep;
        setScrollOffset((o) => Math.max(0, o - step));
        return;
      }

      if (typing) {
        if (key.escape) {
          if (activeStatus === "running" && onCancelRun) {
            onCancelRun();
            return;
          }
          if (draft.length > 0) {
            setDraftAndCursor("", 0);
            return;
          }
          onBackHome?.();
          return;
        }
        if (input === "?" && draft.length === 0) {
          onOpenHelp?.();
          return;
        }
        if (slashCompleting && key.downArrow) {
          setSlashIdx((i) => (i + 1) % slashMatches.length);
          return;
        }
        if (slashCompleting && key.upArrow) {
          setSlashIdx((i) => (i - 1 + slashMatches.length) % slashMatches.length);
          return;
        }
        if (key.tab && !key.shift && slashCompleting && slashMatches[clampedSlashIdx]) {
          const target = slashMatches[clampedSlashIdx]!;
          onSlashTabConsumed?.();
          setDraftAndCursor(target.complete, target.complete.length);
          return;
        }
        if (isNewlineKey(input, key)) {
          setDraftAndCursor(draft.slice(0, cursor) + "\n" + draft.slice(cursor), cursor + 1);
          return;
        }
        if (key.ctrl && input === "s" && activeStatus === "running") {
          const text = draft.trim();
          if (text && onSteerRun) {
            setDraftAndCursor("", 0);
            onSteerRun(text, "inject");
          }
          return;
        }
        if (key.ctrl && input === "d") {
          if (draft.length === 0) {
            onRequestExit?.();
          } else if (cursor < draft.length) {
            setDraftAndCursor(draft.slice(0, cursor) + draft.slice(cursor + 1), cursor);
          }
          return;
        }
        if ((key.ctrl && input === "_") || (key.ctrl && input === "z")) {
          const prev = undoStackRef.current.pop();
          if (prev) setDraftAndCursor(prev.draft, prev.cursor, false);
          return;
        }
        if (key.ctrl && input === "v") {
          handlePasteFromClipboard();
          return;
        }
        if (key.return) {
          if (slashCompleting && slashMatches[clampedSlashIdx]) {
            const target = slashMatches[clampedSlashIdx]!;
            if (target.cmd === "/paste") {
              setDraftAndCursor("", 0, false);
              handlePasteFromClipboard();
              return;
            }
            if (target.cmd === "/copy") {
              setDraftAndCursor("", 0, false);
              onCopy?.("last", "");
              return;
            }
            if (target.complete.endsWith(" ") && draft.trim().toLowerCase() !== target.cmd) {
              setDraftAndCursor(target.complete, target.complete.length);
              return;
            }
            setDraftAndCursor("", 0, false);
            setHistoryIdx(-1);
            savedDraftRef.current = "";
            setHistory((prev) => (prev[prev.length - 1] === target.cmd ? prev : [...prev.slice(-49), target.cmd]));
            setScrollOffset(0);
            onSubmitPrompt?.(target.cmd);
            return;
          }
          const text = draft.trim();
          if (text.toLowerCase() === "/paste") {
            setDraftAndCursor("", 0, false);
            handlePasteFromClipboard();
            return;
          }
          if (text.toLowerCase() === "/copy" || text.toLowerCase().startsWith("/copy ")) {
            const arg = text.slice(5).trim().toLowerCase();
            setDraftAndCursor("", 0, false);
            const target: "last" | "code" | "all" | "draft" =
              arg === "code" ? "code" : arg === "all" ? "all" : arg === "draft" ? "draft" : "last";
            onCopy?.(target, "");
            return;
          }
          setDraftAndCursor("", 0, false);
          setHistoryIdx(-1);
          savedDraftRef.current = "";
          if (text) {
            setHistory((prev) => (prev[prev.length - 1] === text ? prev : [...prev.slice(-49), text]));
            setScrollOffset(0);
            if (text.startsWith("/")) {
              onSubmitPrompt?.(text);
            } else if (activeStatus === "running" && sendMode === "steer" && onSteerRun) {
              onSteerRun(text, "inject");
            } else if (activeStatus === "running" && sendMode === "interrupt" && onSteerRun) {
              onSteerRun(text, "interrupt");
            } else {
              onSubmitPrompt?.(text);
            }
          }
          return;
        }
        if (key.leftArrow && key.meta && draft.length === 0 && cursor === 0) {
          onBackHome?.();
          return;
        }
        if (key.leftArrow && (key.ctrl || key.meta)) {
          setCursor((c) => prevWordIndex(draft, c));
          return;
        }
        if (key.rightArrow && (key.ctrl || key.meta)) {
          setCursor((c) => nextWordIndex(draft, c));
          return;
        }
        if (key.meta && input === "b") {
          setCursor((c) => prevWordIndex(draft, c));
          return;
        }
        if (key.meta && input === "f") {
          setCursor((c) => nextWordIndex(draft, c));
          return;
        }
        if (key.leftArrow) {
          setCursor((c) => Math.max(0, c - 1));
          return;
        }
        if (key.rightArrow) {
          setCursor((c) => Math.min(draft.length, c + 1));
          return;
        }
        if (key.home || (key.ctrl && input === "a")) {
          setCursor((c) => lineStartIndex(draft, c));
          return;
        }
        if (key.end || (key.ctrl && input === "e")) {
          setCursor((c) => lineEndIndex(draft, c));
          return;
        }
        if (key.ctrl && input === "u") {
          setDraftAndCursor("", 0);
          return;
        }
        if (key.ctrl && input === "w") {
          const cut = prevWordIndex(draft, cursor);
          setDraftAndCursor(draft.slice(0, cut) + draft.slice(cursor), cut);
          return;
        }
        if (key.upArrow && history.length > 0 && !slashCompleting && !draft.includes("\n")) {
          if (historyIdx === -1) {
            savedDraftRef.current = draft;
            const nextIdx = history.length - 1;
            const entry = history[nextIdx] ?? "";
            setHistoryIdx(nextIdx);
            setDraftAndCursor(entry, entry.length, false);
          } else if (historyIdx > 0) {
            const nextIdx = historyIdx - 1;
            const entry = history[nextIdx] ?? "";
            setHistoryIdx(nextIdx);
            setDraftAndCursor(entry, entry.length, false);
          }
          return;
        }
        if (key.downArrow && historyIdx !== -1 && !slashCompleting && !draft.includes("\n")) {
          if (historyIdx < history.length - 1) {
            const nextIdx = historyIdx + 1;
            const entry = history[nextIdx] ?? "";
            setHistoryIdx(nextIdx);
            setDraftAndCursor(entry, entry.length, false);
          } else {
            setHistoryIdx(-1);
            const restored = savedDraftRef.current;
            setDraftAndCursor(restored, restored.length, false);
          }
          return;
        }
        if (key.backspace || key.delete) {
          if (cursor > 0) {
            setDraftAndCursor(draft.slice(0, cursor - 1) + draft.slice(cursor), cursor - 1);
          }
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          const clean = normalizePastedText(input);
          if (clean) {
            setDraftAndCursor(draft.slice(0, cursor) + clean + draft.slice(cursor), cursor + clean.length);
          }
        }
        return;
      }

      if (key.escape || key.backspace) {
        onBackHome?.();
      } else if (input === "t") {
        setShowThinking((v) => !v);
      } else if (input === "o" || input === "e") {
        toggleTranscriptExpand();
      } else if (input === "m" && onOpenModelPicker) {
        onOpenModelPicker();
      } else if (input === "?" && onOpenHelp) {
        onOpenHelp();
      } else if (input === "i" || input === "p" || key.return) {
        onComposerStateChange?.({ typing: true, slashCompleting: false, hasDraft: draft.length > 0 });
        setTyping(true);
      }
    },
    { isActive },
  );

  const renderDiffLine = (line: string, idx: number): React.ReactElement => {
    let color = th.muted;
    if (line.startsWith("+++") || line.startsWith("---")) color = th.subtext;
    else if (line.startsWith("+")) color = appSchemes.diffAdded;
    else if (line.startsWith("-")) color = appSchemes.diffRemoved;
    else if (line.startsWith("@@")) color = appSchemes.diffHunk;
    const maxDiffW = Math.max(20, innerWidth - 10);
    const clipped = line.length > maxDiffW ? `${line.slice(0, maxDiffW - 1)}…` : line;
    return (
      <Text key={`diff-${idx}`} color={color}>
        {clipped}
      </Text>
    );
  };

  const sendBadgeColor =
    sendMode === "interrupt" ? th.error : sendMode === "steer" ? th.gold : th.info;

  const diffLines = pendingApproval?.diff_preview ? pendingApproval.diff_preview.split("\n") : [];
  const shownDiffLines = showFullDiff ? diffLines : diffLines.slice(0, 6);
  const doneSteps = steps.filter((s) => s.status === "done").length;
  const approvalArgsLines = pendingApproval
    ? formatJsonPreview(pendingApproval.args_summary, Math.max(20, innerWidth - 10), 5)
    : [];
  const runElapsedMs = Math.max(0, nowMs - (activeStartedAtMs > 0 ? activeStartedAtMs : localRunStartRef.current));
  const composerPrefix = activeStatus === "running" ? `[${sendMode.toUpperCase()}] ❯ ` : "❯ ";
  const composerMaxW = Math.max(16, innerWidth - 4);
  const composerContentLines =
    typing && !pendingApproval
      ? countPaintedInputLines(draft, composerPrefix.length, composerMaxW, 6)
      : 1;
  const composerBoxHeight = Math.max(3, composerContentLines + 2);

  // Exact row budgets for locked non-transcript chrome (metadata moved to App header/footer)
  const showSpinner = activeStatus === "running" && !pendingApproval;
  const stepsRows = steps.length > 0 ? Math.min(steps.length, 8) + 4 : 0;
  const approvalDiffRows =
    shownDiffLines.length > 0
      ? shownDiffLines.length + 2 + (!showFullDiff && diffLines.length > shownDiffLines.length ? 1 : 0)
      : 0;
  const approvalRows = pendingApproval
    ? 1 + 4 + 2 + approvalArgsLines.length + approvalDiffRows + 2 + (approvalAlert ? 2 : 0)
    : 0;
  const queueSteerRows =
    steers.length > 0 || queuedRuns.length > 0
      ? 1 + Math.min(3, steers.length) + (queuedRuns.length > 0 ? 1 + Math.min(3, queuedRuns.length) : 0)
      : 0;
  const slashRows = slashCompleting
    ? 1 + 2 + Math.min(6, slashMatches.length) + (slashMatches.length > 1 ? 1 : 0)
    : 0;
  const spinnerRows = showSpinner ? 1 : 0;
  const fixedChromeRows =
    1 + // transcript top margin
    stepsRows +
    approvalRows +
    queueSteerRows +
    slashRows +
    spinnerRows +
    composerBoxHeight;
  const availableTranscriptRows = Math.max(2, viewportRows - fixedChromeRows);

  // Build exact 1-row virtualized transcript lines (zero Flexbox collapse/overlap)
  const buildTranscriptRows = (withScrollbar: boolean): React.ReactElement[] => {
    const transcriptW = Math.max(24, innerWidth - (withScrollbar ? 2 : 0));
    const proseW = proseMeasure(transcriptW);
    const thoughtWrapW = Math.max(16, proseW - 2);
    const mdW = Math.max(24, transcriptW - 2);
    const rows: React.ReactElement[] = [];
    let turnNumber = 0;
    let modelStep = 0;

    for (let idx = 0; idx < displayEntries.length; idx++) {
      const ent = displayEntries[idx]!;
      const nextEnt = displayEntries[idx + 1];
      const toolGap = nextEnt?.kind === "assistant" || nextEnt?.kind === "user";

      if (ent.kind === "user" && ent.item) {
        turnNumber++;
        modelStep = 0;
        if (toolVerbose) {
          const clock = formatTurnClock(ent.item.createdAtMs);
          const label = clock ? ` Turn ${turnNumber} · ${clock} ` : ` Turn ${turnNumber} `;
          const fill = Math.max(2, transcriptW - label.length - 4);
          rows.push(
            <Text key={`turn-hdr-${ent.key}`}>
              <Text color={th.border}>{"──"}</Text>
              <Text color={th.gold} bold>{label}</Text>
              <Text color={th.border}>{"─".repeat(fill)}</Text>
            </Text>,
          );
        }
        const userLines = wrapText(ent.item.text, Math.max(12, proseW - 4));
        for (let uIdx = 0; uIdx < userLines.length; uIdx++) {
          rows.push(
            <Text key={`u-${ent.key}-${uIdx}`}>
              <Text color={th.gold}>{"│ "}</Text>
              {uIdx === 0 ? (
                <Text bold color={th.gold}>{"❯ "}</Text>
              ) : (
                <Text color={th.muted}>{"  "}</Text>
              )}
              <Text color={th.text}>{userLines[uIdx] || " "}</Text>
            </Text>,
          );
        }
        rows.push(<Text key={`usp-${ent.key}`}> </Text>);
        continue;
      }

      if (ent.kind === "tool_folded") {
        rows.push(
          <Text key={`tf-${ent.key}`} color={th.muted}>
            {"  ▸ "}
            {truncateText(ent.label ?? "", Math.max(16, transcriptW - 14))}
            {ent.extraCount && ent.extraCount > 0 ? ` (+${ent.extraCount})` : ""}
          </Text>,
        );
        if (toolGap) rows.push(<Text key={`tfsp-${ent.key}`}> </Text>);
        continue;
      }

      if (ent.kind === "tool_failed") {
        rows.push(
          <Text key={`te-${ent.key}`} color={th.error}>
            {"  ▸ "}
            {truncateText(ent.label ?? "", Math.max(16, transcriptW - 10))}
          </Text>,
        );
        if (toolGap) rows.push(<Text key={`tesp-${ent.key}`}> </Text>);
        continue;
      }

      if (ent.kind === "tool_single" && ent.item) {
        const detail = parseToolDetail(ent.item);
        const bodyW = Math.max(20, transcriptW - 8);
        if (detail.isResult) {
          const statusColor =
            detail.status === "error"
              ? th.error
              : detail.status === "denied"
                ? th.warning
                : th.success;
          rows.push(
            <Text key={`ts-${ent.key}`}>
              <Text color={statusColor}>{"  ⎿ "}</Text>
              <Text color={th.subtext} bold>{detail.name}</Text>
              <Text color={statusColor}>{` [${detail.status || "ok"}]`}</Text>
            </Text>,
          );
          if (detail.body.trim()) {
            const bodyLines = formatJsonPreview(detail.body, bodyW, 8);
            for (let bIdx = 0; bIdx < bodyLines.length; bIdx++) {
              rows.push(
                <Text key={`tsb-${ent.key}-${bIdx}`}>
                  <Text color={th.border}>{"    │ "}</Text>
                  <Text color={detail.status === "error" ? th.error : th.readOnly}>
                    {bodyLines[bIdx] || " "}
                  </Text>
                </Text>,
              );
            }
          }
        } else {
          rows.push(
            <Text key={`ts-${ent.key}`}>
              <Text color={th.success}>{"  ▸ "}</Text>
              <Text color={th.success} bold>{detail.name}</Text>
              {detail.rawName && detail.rawName !== detail.name ? (
                <Text color={th.readOnly}>{` (${detail.rawName})`}</Text>
              ) : null}
              {detail.tier ? (
                <Text color={th.muted}>{` [${detail.tier}]`}</Text>
              ) : null}
            </Text>,
          );
          if (detail.body.trim()) {
            const argLines = formatJsonPreview(detail.body, bodyW, 8);
            for (let aIdx = 0; aIdx < argLines.length; aIdx++) {
              rows.push(
                <Text key={`tsa-${ent.key}-${aIdx}`}>
                  <Text color={th.border}>{"    │ "}</Text>
                  <Text color={th.subtext}>{argLines[aIdx] || " "}</Text>
                </Text>,
              );
            }
          }
        }
        if (toolGap) rows.push(<Text key={`tssp-${ent.key}`}> </Text>);
        continue;
      }

      // Assistant turn
      modelStep++;
      const hasText = Boolean(ent.item?.text?.trim());
      const hasThinking = Boolean(ent.item?.thinking);
      if (hasThinking) {
        const meta = formatThoughtMeta(ent.item!.thinking!);
        const stepTag = toolVerbose && !hasText ? `Step ${modelStep} · ` : "";
        if (!showThinking) {
          rows.push(
            <Text key={`thc-${ent.key}`}>
              <Text color={th.violet}>{`▎ ${stepTag}Thought (${meta}) ▸`}</Text>
              {transcriptW >= 68 ? (
                <Text color={th.muted}>{"  Ctrl+O expand"}</Text>
              ) : null}
            </Text>,
          );
        } else {
          rows.push(
            <Text key={`thh-${ent.key}`} color={th.violet}>
              {`▎ ${stepTag}Thought (${meta}) ▾`}
            </Text>,
          );
          const allThoughtLines = wrapText(ent.item!.thinking!, thoughtWrapW);
          const shownLines = allThoughtLines.slice(0, MAX_EXPANDED_THOUGHT_LINES);
          for (let lIdx = 0; lIdx < shownLines.length; lIdx++) {
            rows.push(
              <Text key={`thl-${ent.key}-${lIdx}`}>
                <Text color={th.violet}>{"│ "}</Text>
                <Text italic color={th.subtext}>
                  {shownLines[lIdx] || " "}
                </Text>
              </Text>,
            );
          }
          if (allThoughtLines.length > shownLines.length) {
            rows.push(
              <Text key={`thov-${ent.key}`} color={th.muted}>
                {`│ … +${allThoughtLines.length - shownLines.length} more lines`}
              </Text>,
            );
          }
        }
        rows.push(<Text key={`thsp-${ent.key}`}> </Text>);
      }
      if (hasText || !hasThinking) {
        const showStepTag =
          toolVerbose && (modelStep > 1 || Boolean(nextEnt?.kind?.startsWith("tool_")));
        rows.push(
          <Text key={`ah-${ent.key}`}>
            <Text color={th.teal} bold>
              {iconGlyph("brand", icons)}AI-d
            </Text>
            {showStepTag ? <Text color={th.muted}>{` · step ${modelStep}`}</Text> : null}
          </Text>,
        );
        const mdLines = renderMarkdownLines(
          ent.item?.text ?? "",
          mdW,
          th,
          undefined,
          false,
          `a-${ent.key}`,
        );
        for (let mIdx = 0; mIdx < mdLines.length; mIdx++) {
          rows.push(
            <Text key={`al-${ent.key}-${mIdx}`}>
              {"  "}
              {mdLines[mIdx]}
            </Text>,
          );
        }
        rows.push(<Text key={`asp-${ent.key}`}> </Text>);
      }
    }

    if (activeThinking) {
      const meta = formatThoughtMeta(activeThinking);
      const headerBase = `▎ Thought (${meta}) ${showThinking ? "▾" : "▸"}`;
      if (showThinking) {
        rows.push(
          <Text key="act-th-h" color={th.violet}>
            {headerBase}
          </Text>,
        );
        const allThoughtLines = wrapText(activeThinking, thoughtWrapW);
        const shownLines = allThoughtLines.slice(0, MAX_EXPANDED_THOUGHT_LINES);
        for (let lIdx = 0; lIdx < shownLines.length; lIdx++) {
          rows.push(
            <Text key={`act-th-${lIdx}`}>
              <Text color={th.violet}>{"│ "}</Text>
              <Text italic color={th.subtext}>
                {shownLines[lIdx] || " "}
              </Text>
            </Text>,
          );
        }
        if (allThoughtLines.length > shownLines.length) {
          rows.push(
            <Text key="act-th-ov" color={th.muted}>
              {`│ … +${allThoughtLines.length - shownLines.length} more lines`}
            </Text>,
          );
        }
      } else {
        const tailMaxW = Math.max(0, transcriptW - headerBase.length - 3);
        const tail = thoughtTailPreview(activeThinking, tailMaxW);
        rows.push(
          <Text key="act-th-h">
            <Text color={th.violet}>{headerBase}</Text>
            {tail ? <Text italic color={th.muted}>{`  ${tail}`}</Text> : null}
          </Text>,
        );
      }
      if (activeText) rows.push(<Text key="act-th-sp"> </Text>);
    }

    if (activeText) {
      rows.push(
        <Text key="act-h" color={th.teal} bold>
          {iconGlyph("brand", icons)}AI-d
        </Text>,
      );
      const mdLines = renderMarkdownLines(activeText, mdW, th, undefined, false, "act");
      for (let mIdx = 0; mIdx < mdLines.length; mIdx++) {
        rows.push(
          <Text key={`act-l-${mIdx}`}>
            {"  "}
            {mdLines[mIdx]}
          </Text>,
        );
      }
    }

    return rows;
  };

  let transcriptRows = buildTranscriptRows(false);
  const hasScrollbar = transcriptRows.length > availableTranscriptRows;
  if (hasScrollbar) {
    transcriptRows = buildTranscriptRows(true);
  }
  const maxScroll = Math.max(0, transcriptRows.length - availableTranscriptRows);
  const clampedScroll = Math.max(0, Math.min(scrollOffset, maxScroll));
  const endRow = Math.max(0, transcriptRows.length - clampedScroll);
  const startRow = Math.max(0, endRow - availableTranscriptRows);
  scrollMetaRef.current = {
    maxScroll,
    pageStep: availableTranscriptRows,
    totalRows: transcriptRows.length,
    viewportRows: availableTranscriptRows,
    scrollTop: startRow,
  };
  const visibleRows = transcriptRows.slice(startRow, endRow);

  return (
    <Box flexDirection="column" width={innerWidth} height={viewportRows} flexGrow={1}>
      {/* Scrollable 1-row virtualized transcript area (strictly bounded height, never shrinks composer) */}
      <Box
        marginTop={1}
        flexDirection="column"
        flexGrow={1}
        flexShrink={1}
        height={availableTranscriptRows}
        overflowY="hidden"
        width={innerWidth}
      >
        {transcriptRows.length > 0 && (
          <Box flexDirection="row" width={innerWidth} height={availableTranscriptRows}>
            <Box flexDirection="column" flexGrow={1} flexShrink={1} paddingRight={hasScrollbar ? 1 : 0}>
              {visibleRows}
            </Box>
            <ScrollRail
              totalRows={transcriptRows.length}
              viewportRows={availableTranscriptRows}
              scrollTop={startRow}
              dragging={draggingScrollbar}
            />
          </Box>
        )}
      </Box>

      {/* Locked non-transcript widgets */}
      {steps.length > 0 && (
        <Box
          marginTop={1}
          flexShrink={0}
          flexDirection="column"
          borderStyle="round"
          borderColor={th.border}
          paddingX={1}
          width={innerWidth}
        >
            <Text bold color={th.gold}>
              Steps {doneSteps}/{steps.length}{" "}
              <Text color={th.success}>{progressBar(doneSteps, steps.length, 8)}</Text>
            </Text>
            {steps.slice(0, 8).map((st, idx) => {
              const glyph =
                st.status === "done"
                  ? iconGlyph("done", icons)
                  : st.status === "in_progress"
                    ? iconGlyph("running", icons)
                    : st.status === "failed"
                      ? iconGlyph("failed", icons)
                      : st.status === "skipped"
                        ? iconGlyph("skipped", icons)
                        : iconGlyph("pending", icons);
              const color =
                st.status === "done"
                  ? th.success
                  : st.status === "in_progress"
                    ? th.gold
                    : st.status === "failed"
                      ? th.error
                      : th.readOnly;
              return (
                <Text key={`${idx}-${st.title}`} color={color} bold={st.status === "in_progress"}>
                  {glyph}
                  {truncateText(st.title, Math.max(12, innerWidth - 6))}
                </Text>
              );
            })}
          </Box>
        )}

        {pendingApproval && (
          <Box
            marginTop={1}
            flexShrink={0}
            flexDirection="column"
            borderStyle="round"
            borderColor={th.warning}
            paddingX={2}
            paddingY={1}
            width={innerWidth}
          >
            <Box justifyContent="space-between" flexWrap="wrap">
              <Text bold color={th.warning}>
                Approval required [{pendingApproval.capability_tier}]
              </Text>
              <Text color={th.readOnly}>{pendingApproval.sandbox_profile}</Text>
            </Box>
            <Text color={th.text}>
              Tool: <Text bold color={th.info}>{pendingApproval.tool_name}</Text>
            </Text>
            <Box flexDirection="column" paddingLeft={2}>
              {approvalArgsLines.map((ln, idx) => (
                <Text key={`arg-${idx}`} color={th.subtext}>
                  {ln}
                </Text>
              ))}
            </Box>
            {shownDiffLines.length > 0 && (
              <Box
                marginTop={1}
                flexDirection="column"
                borderStyle="single"
                borderColor={th.border}
                paddingX={1}
              >
                {shownDiffLines.map((line, idx) => renderDiffLine(line, idx))}
                {!showFullDiff && diffLines.length > shownDiffLines.length && (
                  <Text color={th.readOnly}>… {diffLines.length - shownDiffLines.length} more lines (i expand)</Text>
                )}
              </Box>
            )}
            <Box marginTop={1} justifyContent="flex-end" gap={2} flexWrap="wrap">
              <AppButton label="y / 1 Allow once" variant="primary" focused={approvalFocus === 0} />
              <AppButton label="s Allow session" variant="secondary" focused={approvalFocus === 1} />
              <AppButton label="n / 2 Deny" variant="secondary" focused={approvalFocus === 2} />
            </Box>
            <AlertBlock message={approvalAlert} severity="error" />
          </Box>
        )}

        {(steers.length > 0 || queuedRuns.length > 0) && (
          <Box marginTop={1} flexShrink={0} flexDirection="column" paddingX={1}>
            {steers.slice(-3).map((sr) => (
              <Text key={sr.steer_id} color={sr.applied ? th.success : th.gold}>
                ↪ Steer [{sr.mode}]: "{truncateText(sr.message, Math.max(16, innerWidth - 36))}"{" "}
                <Text color={sr.applied ? th.success : th.warning}>{sr.applied ? "applied" : "pending"}</Text>
              </Text>
            ))}
            {queuedRuns.length > 0 && (
              <Box flexDirection="column">
                <Text color={th.info}>Queued ({queuedRuns.length})</Text>
                {queuedRuns.slice(0, 3).map((q) => (
                  <Text key={q.run_id} color={th.subtext}>
                    {"  "}
                    {q.queue_position}. "{truncateText(q.prompt, Math.max(16, innerWidth - 14))}"
                  </Text>
                ))}
              </Box>
            )}
          </Box>
        )}

        {slashCompleting && (() => {
          const slashMaxVisible = 6;
          const slashWinStart = Math.max(
            0,
            Math.min(
              Math.max(0, slashMatches.length - slashMaxVisible),
              clampedSlashIdx - Math.floor(slashMaxVisible / 2),
            ),
          );
          const visibleSlashMatches = slashMatches.slice(slashWinStart, slashWinStart + slashMaxVisible);
          return (
            <Box
              marginTop={1}
              flexShrink={0}
              flexDirection="column"
              borderStyle="single"
              borderColor={th.border}
              paddingX={1}
              width={innerWidth}
            >
              {visibleSlashMatches.map((entry, localIdx) => {
                const isSel = slashWinStart + localIdx === clampedSlashIdx;
                const rowBg = isSel ? th.activeBg : undefined;
                return (
                  <Text key={entry.cmd} backgroundColor={rowBg}>
                    <Text color={isSel ? th.gold : th.success} backgroundColor={rowBg} bold={isSel}>
                      {isSel ? "▸ " : "  "}
                      {entry.cmd}
                    </Text>
                    <Text color={isSel ? th.text : th.readOnly} backgroundColor={rowBg}>
                      {"  "}
                      {truncateText(entry.desc, Math.max(10, innerWidth - entry.cmd.length - 8))}
                    </Text>
                  </Text>
                );
              })}
              {slashMatches.length > 1 && (
                <Text color={th.muted}>
                  {truncateText(
                    `↑/↓ select  ·  Enter run  ·  Tab complete  ·  ${clampedSlashIdx + 1}/${slashMatches.length}`,
                    Math.max(16, innerWidth - 4),
                  )}
                </Text>
              )}
            </Box>
          );
        })()}

      {/* Work-you-started row while active run is executing */}
      {showSpinner && (
        <Box flexShrink={0} height={1} paddingX={1}>
          <InlineSpinner
            label={`${activeThinking && !activeText ? "Thinking…" : "Working…"} ${formatRunning(runElapsedMs)}  •  Esc stop`}
            color={th.readOnly}
          />
        </Box>
      )}

      {/* Centered full-width responsive query/composer box (locked height, never collapses) */}
      <Box
        width={innerWidth}
        height={composerBoxHeight}
        minHeight={3}
        flexShrink={0}
        borderStyle="round"
        borderColor={pendingApproval ? th.border : isActive && typing ? th.gold : th.border}
        paddingX={1}
      >
        {typing && !pendingApproval ? (
          <PaintedInput
            value={draft}
            cursor={cursor}
            placeholder={activeStatus === "running" ? "Follow-up or steer…" : "Ask AI-d (/help commands · Ctrl+V paste)"}
            focused={isActive && typing}
            prefix={composerPrefix}
            prefixColor={activeStatus === "running" ? sendBadgeColor : th.gold}
            maxWidth={composerMaxW}
            maxLines={6}
          />
        ) : (
          <Text color={th.readOnly}>
            {pendingApproval ? "Waiting for approval decision" : "Click or press Enter to type"}
          </Text>
        )}
      </Box>
    </Box>
  );
}

export function queuedRunsFromSummary(runs: RunSummary[], prompts?: Record<string, string>): QueuedRunView[] {
  return runs.map((r, i) => ({
    run_id: r.run_id,
    prompt: prompts?.[r.run_id] ?? r.run_id,
    queue_position: r.queue_position ?? i + 1,
  }));
}
