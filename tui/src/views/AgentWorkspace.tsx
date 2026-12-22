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
import { MarkdownText } from "./MarkdownText.js";
import { Badge, Divider, Spinner, formatCtx, progressBar, truncateText, useTheme } from "./theme.js";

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
  sessions: Session[];
  turns: TurnItem[];
  activeThinking: string;
  activeText: string;
  activeStatus: string;
  activeModel?: string;
  policyProfile?: PolicyProfile;
  steps?: StepItem[];
  steers?: SteerRecord[];
  queuedRuns?: QueuedRunView[];
  models?: ProxyModelInfo[];
  workspaceRoot?: string;
  proxyListen?: string;
  pendingApproval: ApprovalRequest | null;
  statusMessage: string;
  budgetSummary?: string;
  compactedCount?: number;
  viewportRows?: number;
  innerWidth?: number;
  isActive: boolean;
  multiPane?: boolean;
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
}

const SLASH_COMMANDS: Array<{ cmd: string; desc: string; complete: string }> = [
  { cmd: "/steer", desc: "Inject steering into active run", complete: "/steer " },
  { cmd: "/now", desc: "Interrupt turn & redirect run", complete: "/now " },
  { cmd: "/queue", desc: "Enqueue follow-up run", complete: "/queue " },
  { cmd: "/pop", desc: "Pop latest queued prompt to edit", complete: "/pop" },
  { cmd: "/clearqueue", desc: "Cancel all queued runs", complete: "/clearqueue" },
  { cmd: "/model", desc: "Switch active model", complete: "/model " },
  { cmd: "/models", desc: "Open live Model Picker", complete: "/models" },
  { cmd: "/mode", desc: "strict | auto-edit | plan", complete: "/mode " },
  { cmd: "/split", desc: "Split pane right (r) or down (d)", complete: "/split " },
  { cmd: "/pane", desc: "zoom|close|swap|rotate|equal|detach", complete: "/pane " },
  { cmd: "/tab", desc: "new|dup|close|rename <name>", complete: "/tab " },
  { cmd: "/layout", desc: "save|single|cockpit|dual|trio", complete: "/layout " },
  { cmd: "/theme", desc: "solar-forge | ollie", complete: "/theme " },
  { cmd: "/new", desc: "Start a fresh session", complete: "/new" },
  { cmd: "/clear", desc: "Clear visible transcript", complete: "/clear" },
  { cmd: "/proxy", desc: "Open Proxy Inspector tab", complete: "/proxy" },
  { cmd: "/eval", desc: "Open Eval Runner tab", complete: "/eval" },
  { cmd: "/help", desc: "Show shortcuts & commands", complete: "/help" },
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
    // Non-JSON summary; return trimmed text.
  }
  return truncateText(rawArgs, 48);
}

function estimateTurnLines(item: TurnItem): number {
  const bodyLines = item.text ? item.text.split("\n").length : 1;
  if (item.role === "tool") return 1;
  return bodyLines + 2;
}

export function AgentWorkspace({
  sessions,
  turns,
  activeThinking,
  activeText,
  activeStatus,
  activeModel = "",
  policyProfile = "default-strict",
  steps = [],
  steers = [],
  queuedRuns = [],
  models = [],
  workspaceRoot = "",
  proxyListen = "127.0.0.1:4000",
  pendingApproval,
  statusMessage,
  budgetSummary = "",
  compactedCount = 0,
  viewportRows = 16,
  innerWidth = 92,
  isActive,
  multiPane = false,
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
}: AgentWorkspaceProps): React.ReactElement {
  const th = useTheme();
  const [showThinking, setShowThinking] = useState(false);
  const [toolVerbose, setToolVerbose] = useState(false);
  const [showFullDiff, setShowFullDiff] = useState(false);
  const [typing, setTyping] = useState(true);
  const [sendMode, setSendMode] = useState<ComposerSendMode>("queue");
  const [draft, setDraft] = useState("");
  const [cursor, setCursor] = useState(0);
  const [history, setHistory] = useState<string[]>([]);
  const [historyIdx, setHistoryIdx] = useState(-1);
  const savedDraftRef = useRef("");
  const [scrollOffset, setScrollOffset] = useState(0);
  const lastClearSignalRef = useRef(clearDraftSignal);
  const lastInjectedSeqRef = useRef<number>(-1);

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

  useEffect(() => {
    if (scrollOffset > 0 && scrollOffset >= turns.length) {
      setScrollOffset(Math.max(0, turns.length - 1));
    }
  }, [turns.length, scrollOffset]);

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

  useInput(
    (input, key) => {
      if (!isActive) return;

      if (key.ctrl && input === "t") {
        setShowThinking((v) => !v);
        return;
      }
      if (key.ctrl && input === "o") {
        setToolVerbose((v) => !v);
        return;
      }
      if (key.ctrl && input === "g") {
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
      if (key.tab && key.shift && !pendingApproval && onCyclePolicyProfile) {
        onCyclePolicyProfile();
        return;
      }

      if (key.pageUp && turns.length > 0) {
        setScrollOffset((o) => Math.min(Math.max(0, turns.length - 1), o + 3));
        return;
      }
      if (key.pageDown) {
        setScrollOffset((o) => Math.max(0, o - 3));
        return;
      }

      if (pendingApproval) {
        if (input === "a" && onDecideApproval) {
          onDecideApproval(pendingApproval.approval_id, "approve_once");
          return;
        }
        if (input === "s" && onDecideApproval) {
          onDecideApproval(pendingApproval.approval_id, "approve_session");
          return;
        }
        if (input === "d" && onDecideApproval) {
          onDecideApproval(pendingApproval.approval_id, "deny");
          return;
        }
        if (input === "i") {
          setShowFullDiff((v) => !v);
          return;
        }
        if (key.escape && activeStatus === "running" && onCancelRun) {
          onCancelRun();
        }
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
        if (key.leftArrow) {
          setCursor((c) => Math.max(0, c - 1));
          return;
        }
        if (key.rightArrow) {
          setCursor((c) => Math.min(draft.length, c + 1));
          return;
        }
        if (key.ctrl && input === "a") {
          setCursor(0);
          return;
        }
        if (key.ctrl && input === "e") {
          setCursor(draft.length);
          return;
        }
        if (key.ctrl && input === "u") {
          setDraftAndCursor("", 0);
          return;
        }
        if (key.ctrl && input === "w") {
          const before = draft.slice(0, cursor).replace(/\s+$/, "");
          const cut = before.lastIndexOf(" ") + 1;
          const next = before.slice(0, cut) + draft.slice(cursor);
          setDraftAndCursor(next, cut);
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
            const next = draft.slice(0, cursor - 1) + draft.slice(cursor);
            setDraftAndCursor(next, cursor - 1);
          }
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          const clean = input.replace(/\r/g, "");
          if (clean) {
            const next = draft.slice(0, cursor) + clean + draft.slice(cursor);
            setDraftAndCursor(next, cursor + clean.length);
          }
        }
        return;
      }

      if (input === "t") {
        setShowThinking((v) => !v);
      } else if (input === "m" && onOpenModelPicker) {
        onOpenModelPicker();
      } else if (input === "?" && onOpenHelp) {
        onOpenHelp();
      } else if (input === "p" || input === "i" || key.return) {
        onComposerStateChange?.({ typing: true, slashCompleting: false, hasDraft: draft.length > 0 });
        setTyping(true);
      }
    },
    { isActive },
  );

  const renderDiffLine = (line: string, idx: number): React.ReactElement => {
    let color = th.muted;
    if (line.startsWith("+++") || line.startsWith("---")) color = th.subtext;
    else if (line.startsWith("+")) color = th.emerald;
    else if (line.startsWith("-")) color = th.rose;
    else if (line.startsWith("@@")) color = th.accent;
    return (
      <Text key={`diff-${idx}`} color={color}>
        {line}
      </Text>
    );
  };

  const endIdx = Math.max(0, turns.length - scrollOffset);
  const visibleTurns: TurnItem[] = [];
  let usedRows = 0;
  const chromeRows =
    (activeThinking || activeText ? 5 : 0) +
    (pendingApproval ? 8 : 0) +
    (steps.length > 0 ? Math.min(steps.length + 2, 7) : 0) +
    (queuedRuns.length > 0 || steers.length > 0 ? 4 : 0);
  const maxTurnRows = Math.max(4, viewportRows - chromeRows);
  for (let i = endIdx - 1; i >= 0; i--) {
    const item = turns[i];
    if (!item) continue;
    const cost = estimateTurnLines(item);
    if (visibleTurns.length > 0 && usedRows + cost > maxTurnRows) {
      break;
    }
    visibleTurns.unshift(item);
    usedRows += cost;
  }
  const hiddenAbove = Math.max(0, endIdx - visibleTurns.length);
  const hiddenBelow = Math.max(0, turns.length - endIdx);

  const statusColor =
    activeStatus === "running"
      ? th.gold
      : activeStatus === "waiting_approval"
        ? th.amber
        : activeStatus === "failed"
          ? th.rose
          : th.emerald;

  const profileBadge =
    policyProfile === "plan-readonly"
      ? { label: "◎ plan", color: th.accent }
      : policyProfile === "auto-edit"
        ? { label: "✎ auto-edit", color: th.amber }
        : { label: "🛡 strict", color: th.emerald };

  const sendBadgeColor =
    sendMode === "interrupt" ? th.vermilion : sendMode === "steer" ? th.gold : th.accent;

  const isEmpty = turns.length === 0 && !activeThinking && !activeText && !pendingApproval && steps.length === 0;
  const diffLines = pendingApproval?.diff_preview ? pendingApproval.diff_preview.split("\n") : [];
  const shownDiffLines = showFullDiff ? diffLines : diffLines.slice(0, 6);
  const beforeCursor = draft.slice(0, cursor);
  const afterCursor = draft.slice(cursor);
  const doneSteps = steps.filter((s) => s.status === "done").length;

  return (
    <Box flexDirection="column" width={innerWidth}>
      {/* Wrapped-safe workspace metadata strip */}
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Box flexWrap="wrap" gap={1}>
          {!multiPane && (
            <Box flexShrink={0}>
              <Text bold color={th.gold}>
                Agent Workspace
              </Text>
            </Box>
          )}
          <Box flexShrink={0}>
            <Badge label={`⚡ ${activeModel || "default"}`} color={th.text} bg={th.activeBg} bold />
          </Box>
          {modelCtx && (
            <Box flexShrink={0}>
              <Badge label={modelCtx} color={th.accent} bg={th.pillBg} />
            </Box>
          )}
        </Box>
        <Box flexWrap="wrap" gap={1}>
          <Box flexShrink={0}>
            <Badge label={`sessions: ${sessions.length}`} color={th.subtext} bg={th.pillBg} />
          </Box>
          <Box flexShrink={0}>
            <Badge label={activeStatus || "idle"} color={statusColor} bg={th.pillBg} bold />
          </Box>
          {compactedCount > 0 && (
            <Box flexShrink={0}>
              <Badge label={`compacted: ${compactedCount}`} color={th.violet} bg={th.pillBg} />
            </Box>
          )}
          {budgetSummary && (
            <Box flexShrink={0}>
              <Badge label={budgetSummary} color={th.emerald} bg={th.pillBg} />
            </Box>
          )}
        </Box>
      </Box>

      <Divider width={innerWidth} />

      {/* Welcome / Empty State (frameless editorial style) */}
      {isEmpty && (
        <Box marginTop={1} flexDirection="column" paddingX={1}>
          <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
            <Text bold color={th.text}>
              ✦ Ready to work with your local llama-swap server
            </Text>
            <Text color={th.emerald}>● connected</Text>
          </Box>
          <Text color={th.subtext}>
            Model: <Text color={th.gold} bold>{activeModel || "default (config route)"}</Text>
            {modelCtx ? <Text color={th.muted}> ({modelCtx} ctx)</Text> : null}
            {workspaceRoot && innerWidth >= 70 ? (
              <Text color={th.muted}>  ·  {truncateText(workspaceRoot, 38)}</Text>
            ) : null}
          </Text>
          <Text color={th.muted}>
            Proxy: <Text color={th.emerald}>http://{proxyListen}</Text>  ·  <Text color={th.gold}>Ctrl+P</Text> splits/tabs  ·  <Text color={th.gold}>/models</Text> picker  ·  <Text color={th.gold}>/help</Text> guide
          </Text>

          {sessions.length > 0 && (
            <Box marginTop={1} flexDirection="column">
              <Text bold color={th.subtext}>
                Recent sessions
              </Text>
              {sessions.slice(0, multiPane ? 2 : 4).map((s) => (
                <Text key={s.session_id} color={th.muted}>
                  • <Text color={th.accent}>{s.session_id}</Text>{" "}
                  <Text color={th.subtext}>({s.agent_name})</Text>{" "}
                  {truncateText(s.title || s.workspace_root, Math.max(16, innerWidth - 36))}
                </Text>
              ))}
            </Box>
          )}
        </Box>
      )}

      {/* Claude-Code-style Scrollable Transcript */}
      {turns.length > 0 && (
        <Box flexDirection="column" marginTop={1}>
          {hiddenAbove > 0 && (
            <Text color={th.muted}>
              ↑ {hiddenAbove} earlier message{hiddenAbove === 1 ? "" : "s"} (PgUp)
            </Text>
          )}
          {visibleTurns.map((item) => {
            if (item.role === "user") {
              return (
                <Box key={item.id} flexDirection="column" marginBottom={1}>
                  <Text color={th.text}>
                    <Text bold color={th.gold}>❯ </Text>
                    {item.text}
                  </Text>
                </Box>
              );
            }
            if (item.role === "tool") {
              const arrowIdx = item.text.indexOf(" -> ");
              if (arrowIdx >= 0) {
                const rest = item.text.slice(arrowIdx + 4);
                const colonIdx = rest.indexOf(": ");
                const status = colonIdx >= 0 ? rest.slice(0, colonIdx) : rest;
                const summary = colonIdx >= 0 ? rest.slice(colonIdx + 2) : "";
                const ok = status === "ok";
                return (
                  <Box key={item.id}>
                    <Text color={ok ? th.muted : th.rose}>
                      {"  ⎿ "}
                      <Text color={ok ? th.subtext : th.rose}>
                        {toolVerbose ? `${status}: ${summary}` : truncateText(summary || status, Math.max(24, innerWidth - 8))}
                      </Text>
                    </Text>
                  </Box>
                );
              }
              const spIdx = item.text.indexOf(" ");
              const rawName = spIdx >= 0 ? item.text.slice(0, spIdx) : item.text;
              const brClose = item.text.indexOf("] ");
              const rawArgs = brClose >= 0 ? item.text.slice(brClose + 2) : "";
              return (
                <Box key={item.id}>
                  <Text color={th.emerald}>
                    {"● "}
                    <Text bold color={th.text}>{prettyToolName(rawName)}</Text>
                    <Text color={th.subtext}>
                      ({toolVerbose ? rawArgs : summarizeToolArgs(rawArgs)})
                    </Text>
                  </Text>
                </Box>
              );
            }
            return (
              <Box key={item.id} flexDirection="column" marginBottom={1}>
                <Text color={th.teal} bold>
                  ✦ aid
                </Text>
                <Box paddingLeft={2} flexDirection="column">
                  <MarkdownText text={item.text} />
                </Box>
              </Box>
            );
          })}
          {hiddenBelow > 0 && (
            <Text color={th.muted}>
              ↓ {hiddenBelow} newer message{hiddenBelow === 1 ? "" : "s"} (PgDn)
            </Text>
          )}
        </Box>
      )}

      {/* Live Streaming / Collapsible Thinking */}
      {(activeStatus === "running" || activeThinking || activeText) && (
        <Box marginTop={1} flexDirection="column">
          {activeThinking && (
            <Box flexDirection="column" marginBottom={activeText ? 1 : 0}>
              <Text color={th.violet}>
                ▎ Thought ({activeThinking.length} chars) {showThinking ? "▾" : "▸"}{" "}
                <Text color={th.muted}>[Ctrl+T / t]</Text>
              </Text>
              {showThinking && (
                <Box paddingLeft={2} flexDirection="column">
                  <Text color={th.subtext}>{activeThinking}</Text>
                </Box>
              )}
            </Box>
          )}
          {activeStatus === "running" && !activeText && (
            <Box gap={2}>
              <Spinner label={activeThinking ? "Thinking…" : "Working…"} />
              <Text color={th.muted}>[Esc] cancel · [Ctrl+G] steer/queue</Text>
            </Box>
          )}
          {activeText && (
            <Box flexDirection="column">
              <Text color={th.teal} bold>
                ✦ aid {activeStatus === "running" ? <Text color={th.muted}>streaming…</Text> : null}
              </Text>
              <Box paddingLeft={2} flexDirection="column">
                <MarkdownText text={activeText} />
              </Box>
            </Box>
          )}
        </Box>
      )}

      {/* Antigravity Live Steps Checklist */}
      {steps.length > 0 && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={th.border}
          paddingX={1}
        >
          <Text bold color={th.gold}>
            ✦ Steps {doneSteps}/{steps.length} <Text color={th.emerald}>{progressBar(doneSteps, steps.length, 8)}</Text>
          </Text>
          {steps.slice(0, 8).map((st, idx) => {
            const glyph =
              st.status === "done"
                ? "✓"
                : st.status === "in_progress"
                  ? "▸"
                  : st.status === "failed"
                    ? "✗"
                    : st.status === "skipped"
                      ? "–"
                      : "○";
            const color =
              st.status === "done"
                ? th.emerald
                : st.status === "in_progress"
                  ? th.gold
                  : st.status === "failed"
                    ? th.rose
                    : th.muted;
            return (
              <Text key={`${idx}-${st.title}`} color={color} bold={st.status === "in_progress"}>
                {glyph} {st.title}
              </Text>
            );
          })}
        </Box>
      )}

      {/* Colorized HITL Approval Card */}
      {pendingApproval && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={th.amber}
          paddingX={1}
        >
          <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
            <Box gap={1}>
              <Text bold color={th.amber}>
                APPROVAL REQUIRED [{pendingApproval.capability_tier}]
              </Text>
              <Text color={th.subtext}>({pendingApproval.sandbox_profile})</Text>
            </Box>
            <Badge label={`🛡 ${pendingApproval.sandbox_profile}`} color={th.emerald} bg={th.pillBg} />
          </Box>
          <Text color={th.text}>
            Tool: <Text bold color={th.accent}>{pendingApproval.tool_name}</Text>
          </Text>
          <Text color={th.subtext}>
            Args: {truncateText(pendingApproval.args_summary, Math.max(24, innerWidth - 10))}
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
                <Text color={th.muted}>… {diffLines.length - shownDiffLines.length} more lines ([i] expand)</Text>
              )}
            </Box>
          )}
          <Box marginTop={1} gap={2} flexWrap="wrap">
            <Text><Text bold color={th.emerald}>[a]</Text> Approve once</Text>
            <Text><Text bold color={th.accent}>[s]</Text> Session grant</Text>
            <Text><Text bold color={th.rose}>[d]</Text> Deny</Text>
            <Text><Text bold color={th.subtext}>[i]</Text> Toggle diff</Text>
          </Box>
        </Box>
      )}

      {/* Live Queue & Steer Dock */}
      {(steers.length > 0 || queuedRuns.length > 0) && (
        <Box marginTop={1} flexDirection="column" paddingX={1}>
          {steers.slice(-3).map((sr) => (
            <Text key={sr.steer_id} color={sr.applied ? th.emerald : th.gold}>
              ↪ Steer [{sr.mode}]: "{truncateText(sr.message, Math.max(20, innerWidth - 36))}"{" "}
              <Text color={sr.applied ? th.emerald : th.amber}>{sr.applied ? "✓ applied" : "⏳ pending"}</Text>
            </Text>
          ))}
          {queuedRuns.length > 0 && (
            <Box flexDirection="column">
              <Text color={th.accent}>
                ↳ Queued ({queuedRuns.length}):{" "}
                <Text color={th.muted}>[Ctrl+K] pop  [/clearqueue] clear</Text>
              </Text>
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

      {/* Slash Command Autocomplete Strip */}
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
              <Text color={idx === 0 ? th.gold : th.emerald} bold={idx === 0}>
                {idx === 0 ? "▸ " : "  "}
                {entry.cmd}
              </Text>
              <Text color={th.muted}>  {entry.desc}</Text>
              {idx === 0 ? <Text color={th.muted}>  [Tab]</Text> : null}
            </Text>
          ))}
        </Box>
      )}

      {/* Always-Unlocked Floating Composer */}
      <Box
        marginTop={1}
        borderStyle="round"
        borderColor={pendingApproval ? th.border : isActive && typing ? th.gold : th.border}
        paddingX={1}
        flexDirection="column"
      >
        {typing && !pendingApproval ? (
          <Text>
            {activeStatus === "running" && (
              <Text bold color={sendBadgeColor}>
                [{sendMode.toUpperCase()}]{" "}
              </Text>
            )}
            <Text bold color={th.gold}>❯ </Text>
            <Text color={th.text}>{beforeCursor}</Text>
            <Text color={th.gold} bold>▏</Text>
            <Text color={th.text}>{afterCursor}</Text>
          </Text>
        ) : (
          <Text color={th.muted}>
            {pendingApproval
              ? "Waiting for approval decision [a/s/d/i]…"
              : "Nav mode — [p/Enter] type · [t] thinking · [m] model · [1/2/3] views · [?] help"}
          </Text>
        )}
      </Box>

      {/* Claude-Code-style Footer Status Strip */}
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Text color={th.muted}>
          <Text color={profileBadge.color} bold>{profileBadge.label}</Text>
          {"  ·  "}
          <Text color={th.gold}>Shift+Tab</Text> mode
          {activeStatus === "running" ? (
            <>
              {"  ·  "}<Text color={sendBadgeColor}>Ctrl+G</Text> send
              {"  ·  "}<Text color={th.gold}>Ctrl+S</Text> steer
            </>
          ) : (
            <>
              {"  ·  "}<Text color={th.gold}>Ctrl+P</Text> panes
              {"  ·  "}<Text color={th.gold}>Ctrl+O</Text> tools
            </>
          )}
        </Text>
        {statusMessage && (
          <Text color={statusMessage.toLowerCase().includes("fail") || statusMessage.toLowerCase().includes("error") ? th.rose : th.emerald}>
            {truncateText(statusMessage, Math.max(20, Math.floor(innerWidth / 2)))}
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
