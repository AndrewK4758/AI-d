import { Box, Static, Text, useInput } from "ink";
import React, { useState } from "react";
import type { ApprovalRequest, Session } from "../client/uds-client.js";

export interface TurnItem {
  id: string;
  role: "user" | "assistant" | "tool";
  text: string;
  thinking?: string;
}

export interface AgentWorkspaceProps {
  sessions: Session[];
  turns: TurnItem[];
  activeThinking: string;
  activeText: string;
  activeStatus: string;
  pendingApproval: ApprovalRequest | null;
  statusMessage: string;
  budgetSummary?: string;
  compactedCount?: number;
  isActive: boolean;
  onComposerModeChange?: (typing: boolean) => void;
  onSubmitPrompt?: (prompt: string) => void;
  onDecideApproval?: (approvalId: string, decision: "approve_once" | "approve_session" | "deny") => void;
}

export function AgentWorkspace({
  sessions,
  turns,
  activeThinking,
  activeText,
  activeStatus,
  pendingApproval,
  statusMessage,
  budgetSummary = "",
  compactedCount = 0,
  isActive,
  onComposerModeChange,
  onSubmitPrompt,
  onDecideApproval,
}: AgentWorkspaceProps): React.ReactElement {
  const [showThinking, setShowThinking] = useState(false);
  const [showFullDiff, setShowFullDiff] = useState(false);
  const [typing, setTyping] = useState(false);
  const [draft, setDraft] = useState("");

  const setMode = (next: boolean) => {
    setTyping(next);
    if (onComposerModeChange) onComposerModeChange(next);
  };

  useInput(
    (input, key) => {
      if (!isActive) return;

      // Typing mode isolates prompt input from global view/quit shortcuts.
      if (typing) {
        if (key.escape) {
          setMode(false);
          return;
        }
        if (key.return) {
          const text = draft.trim();
          setDraft("");
          setMode(false);
          if (text && onSubmitPrompt) {
            onSubmitPrompt(text);
          }
          return;
        }
        if (key.backspace || key.delete) {
          setDraft((d) => d.slice(0, -1));
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          setDraft((d) => d + input);
        }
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
      }

      if (input === "t") {
        setShowThinking((v) => !v);
      } else if (input === "p" || key.return) {
        setMode(true);
      }
    },
    { isActive },
  );

  return (
    <Box flexDirection="column">
      <Text bold color="cyan">
        Agent Workspace (ADK v2) | sessions: {sessions.length} | status: {activeStatus || "idle"}
        {compactedCount > 0 ? ` | compacted: ${compactedCount}` : ""}
        {budgetSummary ? ` | ${budgetSummary}` : ""}
      </Text>

      {turns.length > 0 && (
        <Static items={turns}>
          {(item) => (
            <Box key={item.id} flexDirection="column">
              <Text color={item.role === "user" ? "green" : item.role === "tool" ? "yellow" : "white"}>
                {item.role === "user" ? "> " : item.role === "tool" ? "[tool] " : ""}
                {item.text}
              </Text>
            </Box>
          )}
        </Static>
      )}

      {(activeThinking || activeText) && (
        <Box marginTop={1} flexDirection="column">
          {activeThinking && (
            <Box flexDirection="column">
              <Text color="magenta">
                {showThinking ? "[v]" : "[>]"} Thinking ({activeThinking.length} chars) -- [t] toggle
              </Text>
              {showThinking && <Text color="gray">{activeThinking}</Text>}
            </Box>
          )}
          {activeText && <Text>{activeText}</Text>}
        </Box>
      )}

      {!pendingApproval && turns.length === 0 && !activeText && sessions.length > 0 && (
        <Box marginTop={1} flexDirection="column">
          <Text color="gray">Recent sessions:</Text>
          {sessions.slice(0, 5).map((s) => (
            <Text key={s.session_id} color="gray">
              - {s.session_id} ({s.agent_name}) {s.title || s.workspace_root}
            </Text>
          ))}
        </Box>
      )}

      {pendingApproval && (
        <Box marginTop={1} flexDirection="column" borderStyle="single" borderColor="yellow" paddingX={1}>
          <Text bold color="yellow">
            APPROVAL REQUIRED [{pendingApproval.capability_tier}] ({pendingApproval.sandbox_profile})
          </Text>
          <Text>Tool: {pendingApproval.tool_name}</Text>
          <Text color="gray">Args: {pendingApproval.args_summary}</Text>
          {pendingApproval.diff_preview && (
            <Text color="cyan">
              {showFullDiff
                ? pendingApproval.diff_preview
                : pendingApproval.diff_preview.split("\n").slice(0, 4).join("\n")}
            </Text>
          )}
          <Text bold color="white">
            [a] Approve once  [s] Session grant  [d] Deny  [i] Toggle diff
          </Text>
        </Box>
      )}

      <Box marginTop={1} borderStyle="single" borderColor={typing ? "cyan" : "gray"} paddingX={1}>
        <Text color={typing ? "cyan" : "gray"}>
          {typing ? `prompt> ${draft}_  (Enter submit, Esc cancel)` : "[p/Enter] type prompt | [t] thinking"}
        </Text>
      </Box>

      {statusMessage && (
        <Text color="green" bold>
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
