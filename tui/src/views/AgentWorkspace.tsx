import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type {
  ApprovalRequest,
  ProxyModelInfo,
  RunSummary,
  Session,
  SteerRecord,
  StepItem,
} from "../client/uds-client.js";
import { isCtrlEnterKey, useRawSpecialKeys } from "./keys.js";
import { MarkdownText } from "./MarkdownText.js";
import {
  deriveAppSchemes,
  formatCtx,
  iconGlyph,
  progressBar,
  truncateText,
  useIcons,
  useTheme,
} from "./theme.js";
import { formatRunning } from "./times.js";
import { AlertBlock, AppButton, InlineSpinner, PaintedInput, ScrollRail } from "./ui.js";

export type PolicyProfile = "default-strict" | "auto-edit" | "plan-readonly";
export type ComposerSendMode = "queue" | "steer" | "interrupt";

export interface TurnItem {
  id: string;
  role: "user" | "assistant" | "tool";
  text: string;
  thinking?: string;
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
  sessionTitle?: string;
  sessionId?: string;
  sessions: Session[];
  turns: TurnItem[];
  activeThinking: string;
  activeText: string;
  activeStatus: string;
  activeStartedAtMs?: number;
  activeModel?: string;
  policyProfile?: PolicyProfile;
  steps?: StepItem[];
  steers?: SteerRecord[];
  queuedRuns?: QueuedRunView[];
  models?: ProxyModelInfo[];
  workspaceRoot?: string;
  proxyListen?: string;
  pendingApproval: ApprovalRequest | null;
  budgetSummary?: string;
  compactedCount?: number;
  viewportRows?: number;
  innerWidth?: number;
  isActive: boolean;
  clearDraftSignal?: number;
  injectedDraft?: { seq: number; text: string } | null;
  onComposerStateChange?: (state: ComposerState) => void;
  onSlashTabConsumed?: () => void;
  onSubmitPrompt?: (prompt: string) => void;
  onSteerRun?: (message: string, mode: "inject" | "interrupt") => void;
  onPopQueued?: () => QueuedRunView | string | void;
  onClearQueue?: () => void;
  onCyclePolicyProfile?: () => void;
  onCancelRun?: () => void;
  onDecideApproval?: (approvalId: string, decision: "approve_once" | "approve_session" | "deny") => void;
  onOpenModelPicker?: () => void;
  onOpenHelp?: () => void;
  onBackHome?: () => void;
}

const SLASH_COMMANDS: Array<{ cmd: string; desc: string; complete: string }> = [
  { cmd: "/steer", desc: "Inject steering into active run", complete: "/steer " },
  { cmd: "/now", desc: "Interrupt turn & redirect run", complete: "/now " },
  { cmd: "/queue", desc: "Enqueue follow-up run", complete: "/queue " },
  { cmd: "/pop", desc: "Pop latest queued prompt to edit", complete: "/pop" },
  { cmd: "/clearqueue", desc: "Cancel all queued runs", complete: "/clearqueue" },
  { cmd: "/model", desc: "Switch active model", complete: "/model " },
  { cmd: "/models", desc: "Open model picker", complete: "/models" },
  { cmd: "/mode", desc: "strict | auto-edit | plan", complete: "/mode " },
  { cmd: "/home", desc: "Return to Instances list", complete: "/home" },
  { cmd: "/proxy", desc: "Open Proxy screen", complete: "/proxy" },
  { cmd: "/eval", desc: "Open Evals screen", complete: "/eval" },
  { cmd: "/settings", desc: "Open Settings dialog", complete: "/settings" },
  { cmd: "/messages", desc: "Open Messages log", complete: "/messages" },
  { cmd: "/new", desc: "Start a new instance", complete: "/new" },
  { cmd: "/clear", desc: "Clear visible transcript", complete: "/clear" },
  { cmd: "/help", desc: "Open Help (F1)", complete: "/help" },
  { cmd: "/quit", desc: "Detach TUI (daemon keeps running)", complete: "/quit" },
];

const SEND_MODES: ComposerSendMode[] = ["queue", "steer", "interrupt"];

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
    if (typeof obj.file_name === "string") return obj.file_name;
    if (Array.isArray(obj.steps)) return `${obj.steps.length} steps`;
  } catch {
    // Non-JSON summary; fall through to trimmed string.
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
      const lines = item.text ? item.text.split("\n").length : 1;
      out.push({
        key: item.id,
        kind: item.role,
        item,
        estimatedRows: lines + 2,
      });
      i++;
      continue;
    }

    if (expanded) {
      out.push({ key: item.id, kind: "tool_single", item, estimatedRows: 1 });
      i++;
      continue;
    }

    // MentalDesk tool-run folding: collapse consecutive non-failed tool events into one ▸ row,
    // while keeping failed calls on their own separate ▸ ... (failed) row.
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

export function AgentWorkspace({
  sessionTitle = "",
  sessionId,
  sessions,
  turns,
  activeThinking,
  activeText,
  activeStatus,
  activeStartedAtMs = 0,
  activeModel = "",
  policyProfile = "default-strict",
  steps = [],
  steers = [],
  queuedRuns = [],
  models = [],
  workspaceRoot = "",
  proxyListen = "127.0.0.1:4000",
  pendingApproval,
  budgetSummary = "",
  compactedCount = 0,
  viewportRows = 18,
  innerWidth = 92,
  isActive,
  clearDraftSignal = 0,
  injectedDraft = null,
  onComposerStateChange,
  onSlashTabConsumed,
  onSubmitPrompt,
  onSteerRun,
  onPopQueued,
  onClearQueue,
  onCyclePolicyProfile,
  onCancelRun,
  onDecideApproval,
  onOpenModelPicker,
  onOpenHelp,
  onBackHome,
}: AgentWorkspaceProps): React.ReactElement {
  const th = useTheme();
  const appSchemes = deriveAppSchemes(th);
  const icons = useIcons();

  const [showThinking, setShowThinking] = useState(false);
  const [toolVerbose, setToolVerbose] = useState(false);
  const [showFullDiff, setShowFullDiff] = useState(false);
  const [approvalFocus, setApprovalFocus] = useState(2); // 0: Allow once, 1: Allow session, 2: Deny (safe default)
  const [approvalAlert, setApprovalAlert] = useState("");
  const [typing, setTyping] = useState(true);
  const [sendMode, setSendMode] = useState<ComposerSendMode>("queue");
  const [draft, setDraft] = useState("");
  const [cursor, setCursor] = useState(0);
  const [history, setHistory] = useState<string[]>([]);
  const [historyIdx, setHistoryIdx] = useState(-1);
  const savedDraftRef = useRef("");
  const [scrollOffset, setScrollOffset] = useState(0);
  const [nowMs, setNowMs] = useState(() => Date.now());
  const localRunStartRef = useRef<number>(Date.now());
  const lastClearSignalRef = useRef(clearDraftSignal);
  const lastInjectedSeqRef = useRef<number>(-1);

  useEffect(() => {
    if (pendingApproval) {
      setApprovalFocus(2); // MentalDesk: focus never starts on Allow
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
    if (!draft.startsWith("/")) return [];
    const first = draft.split(/\s+/)[0] ?? "";
    if (draft.includes(" ")) return [];
    return SLASH_COMMANDS.filter((c) => c.cmd.startsWith(first.toLowerCase()));
  }, [draft]);

  const slashCompleting =
    typing && !pendingApproval && slashMatches.length > 0 && draft.startsWith("/") && !draft.includes(" ");

  useEffect(() => {
    if (clearDraftSignal !== lastClearSignalRef.current) {
      lastClearSignalRef.current = clearDraftSignal;
      setDraft("");
      setCursor(0);
      setHistoryIdx(-1);
      onComposerStateChange?.({ typing, slashCompleting: false, hasDraft: false });
    }
  }, [clearDraftSignal, typing, onComposerStateChange]);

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

  const displayEntries = useMemo(() => buildDisplayEntries(turns, toolVerbose), [turns, toolVerbose]);

  useEffect(() => {
    if (scrollOffset > 0 && scrollOffset >= displayEntries.length) {
      setScrollOffset(Math.max(0, displayEntries.length - 1));
    }
  }, [displayEntries.length, scrollOffset]);

  const modelMeta = useMemo(() => models.find((m) => m.id === activeModel), [models, activeModel]);
  const modelCtx = formatCtx(modelMeta?.contextWindow);

  const setDraftAndCursor = (nextDraft: string, nextCursor: number) => {
    const clamped = Math.max(0, Math.min(nextDraft.length, nextCursor));
    const nextSlash =
      typing &&
      !pendingApproval &&
      nextDraft.startsWith("/") &&
      !nextDraft.includes(" ") &&
      SLASH_COMMANDS.some((c) => c.cmd.startsWith(nextDraft.toLowerCase()));
    onComposerStateChange?.({
      typing: typing && !pendingApproval,
      slashCompleting: nextSlash,
      hasDraft: nextDraft.length > 0,
    });
    setDraft(nextDraft);
    setCursor(clamped);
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
      if (!isActive) return;

      // HITL approval dialog follows MentalDesk Dialog buttons rules:
      // Ctrl+Enter allows once, S allows session, Esc denies, Enter does NOTHING.
      if (pendingApproval) {
        if (key.escape) {
          triggerApprovalAction(2);
          return;
        }
        if (isCtrlEnterKey(input, key)) {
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
        if (low === "s") {
          triggerApprovalAction(1);
        } else if (low === "i") {
          setShowFullDiff((v) => !v);
        }
        return;
      }

      if (key.ctrl && input === "t") {
        setShowThinking((v) => !v);
        return;
      }
      if (key.ctrl && input === "o") {
        setToolVerbose((v) => !v);
        return;
      }
      if (key.ctrl && input === "r") {
        setSendMode((m) => SEND_MODES[(SEND_MODES.indexOf(m) + 1) % SEND_MODES.length]!);
        return;
      }
      if (key.ctrl && input === "k") {
        if (queuedRuns.length > 0 && onPopQueued) {
          const popped = onPopQueued();
          if (typeof popped === "string" && popped) {
            setDraftAndCursor(popped, popped.length);
          } else if (popped && typeof popped === "object" && "prompt" in popped) {
            setDraftAndCursor(popped.prompt, popped.prompt.length);
          }
        } else if (typing && cursor < draft.length) {
          setDraftAndCursor(draft.slice(0, cursor), cursor);
        }
        return;
      }
      if (key.tab && key.shift && onCyclePolicyProfile) {
        onCyclePolicyProfile();
        return;
      }
      if (key.pageUp && displayEntries.length > 0) {
        setScrollOffset((o) => Math.min(Math.max(0, displayEntries.length - 1), o + 3));
        return;
      }
      if (key.pageDown) {
        setScrollOffset((o) => Math.max(0, o - 3));
        return;
      }

      if (typing) {
        if (key.escape) {
          if (activeStatus === "running" && onCancelRun) {
            onCancelRun();
            return;
          }
          onComposerStateChange?.({ typing: false, slashCompleting: false, hasDraft: draft.length > 0 });
          setTyping(false);
          return;
        }
        if (key.tab && !key.shift && slashCompleting && slashMatches[0]) {
          onSlashTabConsumed?.();
          setDraftAndCursor(slashMatches[0].complete, slashMatches[0].complete.length);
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
        if (key.return) {
          const text = draft.trim();
          setDraftAndCursor("", 0);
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
          setCursor(0);
          return;
        }
        if (key.end || (key.ctrl && input === "e")) {
          setCursor(draft.length);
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
        if (key.upArrow && history.length > 0 && !slashCompleting) {
          if (historyIdx === -1) {
            savedDraftRef.current = draft;
            const nextIdx = history.length - 1;
            const entry = history[nextIdx] ?? "";
            setHistoryIdx(nextIdx);
            setDraftAndCursor(entry, entry.length);
          } else if (historyIdx > 0) {
            const nextIdx = historyIdx - 1;
            const entry = history[nextIdx] ?? "";
            setHistoryIdx(nextIdx);
            setDraftAndCursor(entry, entry.length);
          }
          return;
        }
        if (key.downArrow && historyIdx !== -1 && !slashCompleting) {
          if (historyIdx < history.length - 1) {
            const nextIdx = historyIdx + 1;
            const entry = history[nextIdx] ?? "";
            setHistoryIdx(nextIdx);
            setDraftAndCursor(entry, entry.length);
          } else {
            setHistoryIdx(-1);
            const restored = savedDraftRef.current;
            setDraftAndCursor(restored, restored.length);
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
          const clean = input.replace(/\r/g, "");
          if (clean) {
            setDraftAndCursor(draft.slice(0, cursor) + clean + draft.slice(cursor), cursor + clean.length);
          }
        }
        return;
      }

      // Instance nav mode (composer blurred)
      if (key.escape || key.backspace) {
        onBackHome?.();
      } else if (input === "t") {
        setShowThinking((v) => !v);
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
    return (
      <Text key={`diff-${idx}`} color={color}>
        {line}
      </Text>
    );
  };

  const endIdx = Math.max(0, displayEntries.length - scrollOffset);
  const visibleEntries: DisplayEntry[] = [];
  let usedRows = 0;
  const chromeRows =
    (activeThinking || activeText || activeStatus === "running" ? 5 : 0) +
    (pendingApproval ? 9 : 0) +
    (steps.length > 0 ? Math.min(steps.length + 2, 7) : 0) +
    (queuedRuns.length > 0 || steers.length > 0 ? 4 : 0);
  const maxTurnRows = Math.max(4, viewportRows - chromeRows);
  for (let i = endIdx - 1; i >= 0; i--) {
    const ent = displayEntries[i];
    if (!ent) continue;
    if (visibleEntries.length > 0 && usedRows + ent.estimatedRows > maxTurnRows) {
      break;
    }
    visibleEntries.unshift(ent);
    usedRows += ent.estimatedRows;
  }

  const profileLabel =
    policyProfile === "plan-readonly"
      ? "◎ plan"
      : policyProfile === "auto-edit"
        ? "◐ auto-edit"
        : "● strict";
  const profileColor =
    policyProfile === "plan-readonly"
      ? th.info
      : policyProfile === "auto-edit"
        ? th.warning
        : th.success;

  const sendBadgeColor =
    sendMode === "interrupt" ? th.error : sendMode === "steer" ? th.gold : th.info;

  const isEmpty =
    displayEntries.length === 0 && !activeThinking && !activeText && !pendingApproval && steps.length === 0;
  const diffLines = pendingApproval?.diff_preview ? pendingApproval.diff_preview.split("\n") : [];
  const shownDiffLines = showFullDiff ? diffLines : diffLines.slice(0, 6);
  const doneSteps = steps.filter((s) => s.status === "done").length;
  const displayTitle = sessionTitle || sessionId || "New instance";
  const hasScrollbar = displayEntries.length > visibleEntries.length;
  const runElapsedMs = Math.max(0, nowMs - (activeStartedAtMs > 0 ? activeStartedAtMs : localRunStartRef.current));

  return (
    <Box flexDirection="column" width={innerWidth}>
      {/* Compact metadata strip */}
      <Box justifyContent="space-between" width={innerWidth}>
        <Box gap={1}>
          <Text bold color={th.text}>
            {truncateText(displayTitle, Math.max(16, Math.floor(innerWidth * 0.45)))}
          </Text>
          <Text color={th.readOnly}>
            {activeModel || "default"}
            {modelCtx ? ` (${modelCtx})` : ""}
          </Text>
        </Box>
        <Box gap={2}>
          <Text color={profileColor}>{profileLabel}</Text>
          {compactedCount > 0 && <Text color={th.violet}>compacted {compactedCount}</Text>}
          {budgetSummary ? <Text color={th.success}>{budgetSummary}</Text> : null}
        </Box>
      </Box>

      {/* Empty state */}
      {isEmpty && (
        <Box marginTop={1} flexDirection="column" paddingX={1}>
          <Text color={th.subtext}>
            Ready on <Text color={th.gold} bold>{activeModel || "default (config route)"}</Text>
            {modelCtx ? <Text color={th.readOnly}> ({modelCtx} ctx)</Text> : null}
          </Text>
          <Text color={th.readOnly}>
            http://{proxyListen}
            {workspaceRoot ? `  •  ${truncateText(workspaceRoot, Math.max(16, innerWidth - 34))}` : ""}
            {`  •  ${sessions.length} instance${sessions.length === 1 ? "" : "s"}`}
          </Text>
        </Box>
      )}

      {/* Transcript with MentalDesk tool-run folding + auto scrollbar */}
      {displayEntries.length > 0 && (
        <Box marginTop={1} flexDirection="row" width={innerWidth}>
          <Box flexDirection="column" flexGrow={1} paddingRight={hasScrollbar ? 1 : 0}>
            {visibleEntries.map((ent) => {
              if (ent.kind === "user" && ent.item) {
                return (
                  <Box key={ent.key} marginBottom={1}>
                    <Text color={th.text}>
                      <Text bold color={th.gold}>❯ </Text>
                      {ent.item.text}
                    </Text>
                  </Box>
                );
              }
              if (ent.kind === "tool_folded") {
                return (
                  <Box key={ent.key}>
                    <Text color={th.muted}>
                      ▸ {truncateText(ent.label ?? "", Math.max(20, innerWidth - 12))}
                      {ent.extraCount && ent.extraCount > 0 ? ` (+${ent.extraCount})` : ""}
                    </Text>
                  </Box>
                );
              }
              if (ent.kind === "tool_failed") {
                return (
                  <Box key={ent.key}>
                    <Text color={th.error}>
                      ▸ {truncateText(ent.label ?? "", Math.max(20, innerWidth - 8))}
                    </Text>
                  </Box>
                );
              }
              if (ent.kind === "tool_single" && ent.item) {
                const isRes = ent.item.text.includes(" -> ");
                return (
                  <Box key={ent.key}>
                    <Text color={isRes ? th.readOnly : th.success}>
                      {isRes ? "  ⎿ " : "▸ "}
                      <Text color={ent.item.text.includes(" -> error:") ? th.error : th.subtext}>
                        {truncateText(ent.item.text, Math.max(20, innerWidth - 8))}
                      </Text>
                    </Text>
                  </Box>
                );
              }
              return (
                <Box key={ent.key} flexDirection="column" marginBottom={1}>
                  <Text color={th.teal} bold>
                    {iconGlyph("brand", icons)}aid
                  </Text>
                  <Box paddingLeft={2} flexDirection="column">
                    <MarkdownText text={ent.item?.text ?? ""} />
                  </Box>
                </Box>
              );
            })}
          </Box>
          <ScrollRail
            totalRows={displayEntries.length}
            viewportRows={visibleEntries.length}
            scrollTop={Math.max(0, endIdx - visibleEntries.length)}
          />
        </Box>
      )}

      {/* Collapsible Thinking & streaming output */}
      {(activeThinking || activeText) && (
        <Box marginTop={1} flexDirection="column">
          {activeThinking && (
            <Box flexDirection="column" marginBottom={activeText ? 1 : 0}>
              <Text color={th.violet}>
                ▎ Thought ({activeThinking.length} chars) {showThinking ? "▾" : "▸"}
              </Text>
              {showThinking && (
                <Box paddingLeft={2} flexDirection="column">
                  <Text color={th.subtext}>{activeThinking}</Text>
                </Box>
              )}
            </Box>
          )}
          {activeText && (
            <Box flexDirection="column">
              <Text color={th.teal} bold>
                {iconGlyph("brand", icons)}aid
              </Text>
              <Box paddingLeft={2} flexDirection="column">
                <MarkdownText text={activeText} />
              </Box>
            </Box>
          )}
        </Box>
      )}

      {/* Antigravity live steps checklist */}
      {steps.length > 0 && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={th.border}
          paddingX={1}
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
                {st.title}
              </Text>
            );
          })}
        </Box>
      )}

      {/* HITL Approval Dialog (MentalDesk Dialog buttons: no hint row, focus starts on Deny, Enter ignored) */}
      {pendingApproval && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={th.warning}
          paddingX={2}
          paddingY={1}
        >
          <Box justifyContent="space-between">
            <Text bold color={th.warning}>
              Approval required [{pendingApproval.capability_tier}]
            </Text>
            <Text color={th.readOnly}>{pendingApproval.sandbox_profile}</Text>
          </Box>
          <Text color={th.text}>
            Tool: <Text bold color={th.info}>{pendingApproval.tool_name}</Text>
          </Text>
          <Text color={th.subtext}>
            {truncateText(pendingApproval.args_summary, Math.max(24, innerWidth - 8))}
          </Text>
          {shownDiffLines.length > 0 && (
            <Box
              marginTop={1}
              flexDirection="column"
              borderStyle="single"
              borderColor={th.border}
              paddingX={1}
            >
              {shownDiffLines.map(renderDiffLine)}
              {!showFullDiff && diffLines.length > shownDiffLines.length && (
                <Text color={th.readOnly}>… {diffLines.length - shownDiffLines.length} more lines (I expand)</Text>
              )}
            </Box>
          )}
          <Box marginTop={1} justifyContent="flex-end" gap={2}>
            <AppButton label="Ctrl+Enter Allow once" variant="primary" focused={approvalFocus === 0} />
            <AppButton label="S Allow session" variant="secondary" focused={approvalFocus === 1} />
            <AppButton label="Esc Deny" variant="secondary" focused={approvalFocus === 2} />
          </Box>
          <AlertBlock message={approvalAlert} severity="error" />
        </Box>
      )}

      {/* Queue & Steer Dock */}
      {(steers.length > 0 || queuedRuns.length > 0) && (
        <Box marginTop={1} flexDirection="column" paddingX={1}>
          {steers.slice(-3).map((sr) => (
            <Text key={sr.steer_id} color={sr.applied ? th.success : th.gold}>
              ↪ Steer [{sr.mode}]: "{truncateText(sr.message, Math.max(20, innerWidth - 36))}"{" "}
              <Text color={sr.applied ? th.success : th.warning}>{sr.applied ? "applied" : "pending"}</Text>
            </Text>
          ))}
          {queuedRuns.length > 0 && (
            <Box flexDirection="column">
              <Text color={th.info}>Queued ({queuedRuns.length})</Text>
              {queuedRuns.slice(0, 3).map((q) => (
                <Text key={q.run_id} color={th.subtext}>
                  {"  "}
                  {q.queue_position}. "{truncateText(q.prompt, Math.max(20, innerWidth - 14))}"
                </Text>
              ))}
            </Box>
          )}
        </Box>
      )}

      {/* Slash Command Autocomplete */}
      {slashCompleting && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="single"
          borderColor={th.border}
          paddingX={1}
        >
          {slashMatches.slice(0, 6).map((entry, idx) => (
            <Text key={entry.cmd}>
              <Text color={idx === 0 ? th.gold : th.success} bold={idx === 0}>
                {idx === 0 ? "▸ " : "  "}
                {entry.cmd}
              </Text>
              <Text color={th.readOnly}>  {entry.desc}</Text>
            </Text>
          ))}
        </Box>
      )}

      {/* Work-you-started row while active run is executing */}
      {activeStatus === "running" && !pendingApproval && (
        <Box marginTop={1} paddingX={1}>
          <InlineSpinner
            label={`${activeThinking && !activeText ? "Thinking…" : "Working…"} ${formatRunning(runElapsedMs)}  •  Esc stop`}
            color={th.readOnly}
          />
        </Box>
      )}

      {/* Composer with MentalDesk painted non-blinking block caret */}
      <Box
        marginTop={1}
        borderStyle="round"
        borderColor={pendingApproval ? th.border : isActive && typing ? th.gold : th.border}
        paddingX={1}
      >
        {typing && !pendingApproval ? (
          <PaintedInput
            value={draft}
            cursor={cursor}
            placeholder={activeStatus === "running" ? "Follow-up or steer…" : "Ask aid or type / for commands"}
            focused={isActive && typing}
            prefix={activeStatus === "running" ? `[${sendMode.toUpperCase()}] ❯ ` : "❯ "}
            prefixColor={activeStatus === "running" ? sendBadgeColor : th.gold}
          />
        ) : (
          <Text color={th.readOnly}>
            {pendingApproval
              ? "Waiting for approval decision"
              : "Instance nav mode"}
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
