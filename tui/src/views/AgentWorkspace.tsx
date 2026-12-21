import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type { ApprovalRequest, ProxyModelInfo, Session } from "../client/uds-client.js";
import { MarkdownText } from "./MarkdownText.js";
import { Badge, Divider, Spinner, formatCtx, palette, truncateText } from "./theme.js";

export interface TurnItem {
  id: string;
  role: "user" | "assistant" | "tool";
  text: string;
  thinking?: string;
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
  clearDraftSignal?: number;
  onComposerStateChange?: (state: ComposerState) => void;
  onSlashTabConsumed?: () => void;
  onSubmitPrompt?: (prompt: string) => void;
  onCancelRun?: () => void;
  onDecideApproval?: (approvalId: string, decision: "approve_once" | "approve_session" | "deny") => void;
  onOpenModelPicker?: () => void;
  onOpenHelp?: () => void;
}

const SLASH_COMMANDS: Array<{ cmd: string; desc: string; complete: string }> = [
  { cmd: "/model", desc: "Switch active model", complete: "/model " },
  { cmd: "/models", desc: "Open live Model Picker", complete: "/models" },
  { cmd: "/new", desc: "Start a fresh session", complete: "/new" },
  { cmd: "/clear", desc: "Clear visible transcript", complete: "/clear" },
  { cmd: "/proxy", desc: "Open Proxy Inspector tab", complete: "/proxy" },
  { cmd: "/eval", desc: "Open Eval Runner tab", complete: "/eval" },
  { cmd: "/help", desc: "Show shortcuts & commands", complete: "/help" },
  { cmd: "/quit", desc: "Detach TUI (daemon keeps running)", complete: "/quit" },
];

function estimateTurnLines(item: TurnItem): number {
  const bodyLines = item.text ? item.text.split("\n").length : 1;
  if (item.role === "tool") return Math.min(bodyLines, 3);
  return bodyLines + 2;
}

function renderDiffLine(line: string, idx: number): React.ReactElement {
  let color: string = palette.muted;
  if (line.startsWith("+++") || line.startsWith("---")) {
    color = palette.subtext;
  } else if (line.startsWith("+")) {
    color = palette.emerald;
  } else if (line.startsWith("-")) {
    color = palette.rose;
  } else if (line.startsWith("@@")) {
    color = palette.accent;
  }
  return (
    <Text key={`diff-${idx}`} color={color}>
      {line}
    </Text>
  );
}

export function AgentWorkspace({
  sessions,
  turns,
  activeThinking,
  activeText,
  activeStatus,
  activeModel = "",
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
  clearDraftSignal = 0,
  onComposerStateChange,
  onSlashTabConsumed,
  onSubmitPrompt,
  onCancelRun,
  onDecideApproval,
  onOpenModelPicker,
  onOpenHelp,
}: AgentWorkspaceProps): React.ReactElement {
  const [showThinking, setShowThinking] = useState(false);
  const [showFullDiff, setShowFullDiff] = useState(false);
  const [typing, setTyping] = useState(true);
  const [draft, setDraft] = useState("");
  const [cursor, setCursor] = useState(0);
  const [history, setHistory] = useState<string[]>([]);
  const [historyIdx, setHistoryIdx] = useState(-1);
  const savedDraftRef = useRef("");
  const [scrollOffset, setScrollOffset] = useState(0);
  const lastClearSignalRef = useRef(clearDraftSignal);

  const slashMatches = useMemo(() => {
    if (!draft.startsWith("/")) return [];
    const first = draft.split(/\s+/)[0] ?? "";
    if (draft.includes(" ")) return [];
    return SLASH_COMMANDS.filter((c) => c.cmd.startsWith(first.toLowerCase()));
  }, [draft]);

  const slashCompleting = typing && !pendingApproval && slashMatches.length > 0 && draft.startsWith("/") && !draft.includes(" ");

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
    onComposerStateChange?.({
      typing: typing && !pendingApproval,
      slashCompleting,
      hasDraft: draft.length > 0,
    });
  }, [typing, pendingApproval, slashCompleting, draft.length, onComposerStateChange]);

  // Keep transcript pinned when new turns arrive and user wasn't scrolled up.
  useEffect(() => {
    if (scrollOffset > 0 && scrollOffset >= turns.length) {
      setScrollOffset(Math.max(0, turns.length - 1));
    }
  }, [turns.length, scrollOffset]);

  const modelMeta = useMemo(() => models.find((m) => m.id === activeModel), [models, activeModel]);
  const modelCtx = formatCtx(modelMeta?.contextWindow);

  const setDraftAndCursor = (nextDraft: string, nextCursor: number) => {
    const clamped = Math.max(0, Math.min(nextDraft.length, nextCursor));
    const nextSlash = typing && !pendingApproval && nextDraft.startsWith("/") && !nextDraft.includes(" ") &&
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

      // Global agent shortcuts while focused or blurred.
      if (key.ctrl && input === "t") {
        setShowThinking((v) => !v);
        return;
      }

      // Transcript scrolling works in either mode.
      if (key.pageUp && turns.length > 0) {
        setScrollOffset((o) => Math.min(Math.max(0, turns.length - 1), o + 3));
        return;
      }
      if (key.pageDown) {
        setScrollOffset((o) => Math.max(0, o - 3));
        return;
      }

      // Approval actions work immediately whenever an approval card is visible.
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

      // Always-ready composer editing mode.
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
        if (key.tab && slashCompleting && slashMatches[0]) {
          onSlashTabConsumed?.();
          setDraftAndCursor(slashMatches[0].complete, slashMatches[0].complete.length);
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
            onSubmitPrompt?.(text);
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

      // Navigation mode (after pressing Esc to blur composer).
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

  // Compute scrollable window inside the bordered frame (no <Static>).
  const endIdx = Math.max(0, turns.length - scrollOffset);
  const visibleTurns: TurnItem[] = [];
  let usedRows = 0;
  const maxTurnRows = Math.max(6, viewportRows - (activeThinking || activeText ? 6 : 0) - (pendingApproval ? 9 : 0));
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
      ? palette.accent
      : activeStatus === "waiting_approval"
        ? palette.amber
        : activeStatus === "failed"
          ? palette.rose
          : palette.emerald;

  const isEmpty = turns.length === 0 && !activeThinking && !activeText && !pendingApproval;
  const diffLines = pendingApproval?.diff_preview ? pendingApproval.diff_preview.split("\n") : [];
  const shownDiffLines = showFullDiff ? diffLines : diffLines.slice(0, 6);

  const beforeCursor = draft.slice(0, cursor);
  const afterCursor = draft.slice(cursor);

  return (
    <Box flexDirection="column">
      {/* Wrapped-safe workspace metadata strip */}
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Box flexWrap="wrap" gap={1}>
          <Box flexShrink={0}>
            <Text bold color={palette.accent}>
              Agent Workspace
            </Text>
          </Box>
          <Box flexShrink={0}>
            <Badge label={`⚡ ${activeModel || "default"}`} color={palette.text} bg={palette.activeBg} bold />
          </Box>
          {modelCtx && (
            <Box flexShrink={0}>
              <Badge label={modelCtx} color={palette.accent} bg={palette.pillBg} />
            </Box>
          )}
        </Box>
        <Box flexWrap="wrap" gap={1}>
          <Box flexShrink={0}>
            <Badge label={`sessions: ${sessions.length}`} color={palette.subtext} bg={palette.pillBg} />
          </Box>
          <Box flexShrink={0}>
            <Badge label={activeStatus || "idle"} color={statusColor} bg={palette.pillBg} bold />
          </Box>
          {compactedCount > 0 && (
            <Box flexShrink={0}>
              <Badge label={`compacted: ${compactedCount}`} color={palette.violet} bg={palette.pillBg} />
            </Box>
          )}
          {budgetSummary && (
            <Box flexShrink={0}>
              <Badge label={budgetSummary} color={palette.emerald} bg={palette.pillBg} />
            </Box>
          )}
        </Box>
      </Box>

      <Divider width={innerWidth} />

      {/* Welcome / Empty State Card */}
      {isEmpty && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={palette.border}
          paddingX={2}
          paddingY={1}
        >
          <Box justifyContent="space-between" flexWrap="wrap">
            <Text bold color={palette.text}>
              ✦ Ready to work with your local llama-swap server
            </Text>
            <Text color={palette.emerald}>● connected</Text>
          </Box>
          <Box marginTop={1} flexDirection="column">
            <Text color={palette.subtext}>
              Model: <Text color={palette.accent} bold>{activeModel || "default (config route)"}</Text>
              {modelCtx ? <Text color={palette.muted}> ({modelCtx} ctx)</Text> : null}
              {workspaceRoot ? <Text color={palette.muted}>  |  ws: {truncateText(workspaceRoot, 44)}</Text> : null}
            </Text>
            <Text color={palette.subtext}>
              Proxy: <Text color={palette.emerald}>http://{proxyListen}</Text>
              <Text color={palette.muted}>  |  Type directly, /models to switch, /help for commands</Text>
            </Text>
          </Box>

          {sessions.length > 0 && (
            <Box marginTop={1} flexDirection="column">
              <Text bold color={palette.subtext}>
                Recent sessions
              </Text>
              {sessions.slice(0, 4).map((s) => (
                <Text key={s.session_id} color={palette.muted}>
                  • <Text color={palette.accent}>{s.session_id}</Text>{" "}
                  <Text color={palette.subtext}>({s.agent_name})</Text>{" "}
                  {truncateText(s.title || s.workspace_root, Math.max(20, innerWidth - 36))}
                </Text>
              ))}
            </Box>
          )}
        </Box>
      )}

      {/* Scrollable Transcript Inside Frame */}
      {turns.length > 0 && (
        <Box flexDirection="column" marginTop={1}>
          {hiddenAbove > 0 && (
            <Text color={palette.muted}>
              ↑ {hiddenAbove} earlier message{hiddenAbove === 1 ? "" : "s"} (PgUp)
            </Text>
          )}
          {visibleTurns.map((item) => {
            if (item.role === "user") {
              return (
                <Box key={item.id} flexDirection="column" marginBottom={1}>
                  <Text color={palette.accent} bold>
                    ▎ You
                  </Text>
                  <Text color={palette.text}>  {item.text}</Text>
                </Box>
              );
            }
            if (item.role === "tool") {
              const isResult = item.text.includes(" -> ");
              return (
                <Box key={item.id} marginBottom={0}>
                  <Text color={isResult ? palette.emerald : palette.amber}>
                    {isResult ? "  ✓ " : "  ⚙ "}
                    <Text color={palette.subtext}>{truncateText(item.text, Math.max(30, innerWidth - 6))}</Text>
                  </Text>
                </Box>
              );
            }
            return (
              <Box key={item.id} flexDirection="column" marginBottom={1}>
                <Text color={palette.emerald} bold>
                  ✦ aid
                </Text>
                <Box paddingLeft={2} flexDirection="column">
                  <MarkdownText text={item.text} />
                </Box>
              </Box>
            );
          })}
          {hiddenBelow > 0 && (
            <Text color={palette.muted}>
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
              <Text color={palette.violet}>
                ▎ [{showThinking ? "▾" : "▸"}] Thinking ({activeThinking.length} chars){" "}
                <Text color={palette.muted}>-- [Ctrl+T / t] toggle</Text>
              </Text>
              {showThinking && (
                <Box paddingLeft={2} flexDirection="column">
                  <Text color={palette.subtext}>{activeThinking}</Text>
                </Box>
              )}
            </Box>
          )}
          {activeStatus === "running" && !activeText && (
            <Box gap={2}>
              <Spinner label={activeThinking ? "Thinking…" : "Generating…"} />
              <Text color={palette.muted}>[Esc] cancel</Text>
            </Box>
          )}
          {activeText && (
            <Box flexDirection="column">
              <Text color={palette.emerald} bold>
                ✦ aid {activeStatus === "running" ? <Text color={palette.muted}>streaming…</Text> : null}
              </Text>
              <Box paddingLeft={2} flexDirection="column">
                <MarkdownText text={activeText} />
              </Box>
            </Box>
          )}
        </Box>
      )}

      {/* Colorized HITL Approval Card */}
      {pendingApproval && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={palette.amber}
          paddingX={1}
        >
          <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
            <Box gap={1}>
              <Text bold color={palette.amber}>
                APPROVAL REQUIRED [{pendingApproval.capability_tier}]
              </Text>
              <Text color={palette.subtext}>({pendingApproval.sandbox_profile})</Text>
            </Box>
            <Badge label={`🛡 ${pendingApproval.sandbox_profile}`} color={palette.emerald} bg={palette.pillBg} />
          </Box>
          <Text color={palette.text}>
            Tool: <Text bold color={palette.accent}>{pendingApproval.tool_name}</Text>
          </Text>
          <Text color={palette.subtext}>
            Args: {truncateText(pendingApproval.args_summary, Math.max(30, innerWidth - 10))}
          </Text>
          {shownDiffLines.length > 0 && (
            <Box
              marginTop={1}
              flexDirection="column"
              borderStyle="single"
              borderColor={palette.border}
              paddingX={1}
            >
              {shownDiffLines.map(renderDiffLine)}
              {!showFullDiff && diffLines.length > shownDiffLines.length && (
                <Text color={palette.muted}>… {diffLines.length - shownDiffLines.length} more lines ([i] expand)</Text>
              )}
            </Box>
          )}
          <Box marginTop={1} gap={2} flexWrap="wrap">
            <Text>
              <Text bold color={palette.emerald}>[a]</Text> <Text color={palette.text}>Approve once</Text>
            </Text>
            <Text>
              <Text bold color={palette.accent}>[s]</Text> <Text color={palette.text}>Session grant</Text>
            </Text>
            <Text>
              <Text bold color={palette.rose}>[d]</Text> <Text color={palette.text}>Deny</Text>
            </Text>
            <Text>
              <Text bold color={palette.subtext}>[i]</Text> <Text color={palette.muted}>Toggle diff</Text>
            </Text>
          </Box>
        </Box>
      )}

      {/* Slash Command Autocomplete Strip */}
      {slashCompleting && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="single"
          borderColor={palette.border}
          paddingX={1}
        >
          {slashMatches.map((entry, idx) => (
            <Text key={entry.cmd}>
              <Text color={idx === 0 ? palette.accent : palette.emerald} bold={idx === 0}>
                {idx === 0 ? "▸ " : "  "}
                {entry.cmd}
              </Text>
              <Text color={palette.muted}>  {entry.desc}</Text>
              {idx === 0 ? <Text color={palette.muted}>  [Tab]</Text> : null}
            </Text>
          ))}
        </Box>
      )}

      {/* Always-Ready Ergonomic Composer */}
      <Box
        marginTop={1}
        borderStyle="round"
        borderColor={pendingApproval ? palette.border : typing ? palette.accent : palette.border}
        paddingX={1}
        flexDirection="column"
      >
        {typing && !pendingApproval ? (
          <Text>
            <Text bold color={palette.accent}>❯ </Text>
            <Text color={palette.text}>{beforeCursor}</Text>
            <Text color={palette.accent} bold>▏</Text>
            <Text color={palette.text}>{afterCursor}</Text>
          </Text>
        ) : (
          <Text color={palette.muted}>
            {pendingApproval
              ? "Waiting for approval decision [a/s/d/i]…"
              : "Nav mode -- [p/Enter] type prompt | [t] thinking | [m] model | [1/2/3] views | [?] help"}
          </Text>
        )}
      </Box>

      {statusMessage && (
        <Text color={statusMessage.toLowerCase().includes("fail") || statusMessage.toLowerCase().includes("error") ? palette.rose : palette.emerald}>
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
