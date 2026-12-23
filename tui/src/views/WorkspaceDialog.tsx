import os from "node:os";
import path from "node:path";
import { Box, Text, useInput } from "ink";
import React, { useMemo, useState } from "react";
import type { ContextDir } from "../client/uds-client.js";
import { normalizePastedText, readClipboard } from "./clipboard.js";
import { shortenHome } from "./columns.js";
import { isCtrlEnterKey, usePasteListener, useRawSpecialKeys } from "./keys.js";
import { isMouseSequence, stripMouseSequences } from "./mouse.js";
import { truncateText, useTheme } from "./theme.js";
import { AlertBlock, AppButton, PaintedInput } from "./ui.js";

export interface WorkspaceDialogProps {
  title?: string;
  primaryWorkspace: string;
  sessionDirs: ContextDir[];
  globalDirs: ContextDir[];
  canEditGlobal?: boolean;
  maxWidth?: number;
  isActive: boolean;
  onReadClipboard?: () => Promise<string | null>;
  onUpdateWorkspace: (nextPath: string) => void;
  onUpdateSessionDirs: (nextDirs: ContextDir[]) => void;
  onUpdateGlobalDirs?: (nextDirs: ContextDir[]) => void;
  onClose: () => void;
}

interface CombinedEntry {
  scope: "session" | "global";
  index: number;
  dir: ContextDir;
}

interface AddDirFormState {
  pathValue: string;
  cursor: number;
  mode: "rw" | "ro";
  scope: "session" | "global";
  fieldIdx: number; // 0: path, 1: mode, 2: scope (if canEditGlobal)
}

function resolveUserDir(raw: string, baseDir: string): { path?: string; error?: string } {
  const trimmed = raw.trim();
  if (!trimmed) {
    return { error: "Directory path cannot be empty" };
  }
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
  if (clean === "/") {
    return { error: "Filesystem root '/' is not allowed" };
  }
  return { path: clean };
}

export function WorkspaceDialog({
  title = "Workspace & Context Directories",
  primaryWorkspace,
  sessionDirs,
  globalDirs,
  canEditGlobal = false,
  maxWidth = 84,
  isActive,
  onReadClipboard,
  onUpdateWorkspace,
  onUpdateSessionDirs,
  onUpdateGlobalDirs,
  onClose,
}: WorkspaceDialogProps): React.ReactElement {
  const th = useTheme();
  const boxWidth = Math.max(46, Math.min(84, maxWidth - 4));
  const contentWidth = boxWidth - 6;

  const entries = useMemo<CombinedEntry[]>(() => {
    const list: CombinedEntry[] = [];
    sessionDirs.forEach((dir, index) => list.push({ scope: "session", index, dir }));
    globalDirs.forEach((dir, index) => list.push({ scope: "global", index, dir }));
    return list;
  }, [sessionDirs, globalDirs]);

  const [selectedIdx, setSelectedIdx] = useState(0);
  const [editingPrimary, setEditingPrimary] = useState(false);
  const [primaryDraft, setPrimaryDraft] = useState(primaryWorkspace);
  const [primaryCursor, setPrimaryCursor] = useState(primaryWorkspace.length);
  const [addForm, setAddForm] = useState<AddDirFormState | null>(null);
  const [errorText, setErrorText] = useState("");

  const clampedIdx = entries.length === 0 ? 0 : Math.min(selectedIdx, entries.length - 1);
  const maxFields = canEditGlobal ? 3 : 2;

  const insertIntoPrimary = (raw: string) => {
    const clean = normalizePastedText(raw, true);
    if (!clean) return;
    setErrorText("");
    setPrimaryDraft((prev) => prev.slice(0, primaryCursor) + clean + prev.slice(primaryCursor));
    setPrimaryCursor((c) => c + clean.length);
  };

  const insertIntoAddPath = (raw: string) => {
    const clean = stripMouseSequences(normalizePastedText(raw, true));
    if (!clean) return;
    setErrorText("");
    setAddForm((prev) =>
      prev
        ? {
            ...prev,
            pathValue: prev.pathValue.slice(0, prev.cursor) + clean + prev.pathValue.slice(prev.cursor),
            cursor: prev.cursor + clean.length,
          }
        : null,
    );
  };

  usePasteListener(isActive && (editingPrimary || Boolean(addForm && addForm.fieldIdx === 0)), (raw) => {
    if (editingPrimary) insertIntoPrimary(raw);
    else if (addForm) insertIntoAddPath(raw);
  });

  const submitPrimary = () => {
    const res = resolveUserDir(primaryDraft, primaryWorkspace);
    if (res.error || !res.path) {
      setErrorText(res.error ?? "Invalid directory path");
      return;
    }
    setErrorText("");
    setEditingPrimary(false);
    onUpdateWorkspace(res.path);
  };

  const submitAddForm = (form: AddDirFormState) => {
    const res = resolveUserDir(form.pathValue, primaryWorkspace);
    if (res.error || !res.path) {
      setErrorText(res.error ?? "Invalid directory path");
      return;
    }
    const targetPath = res.path;
    const entry: ContextDir = { path: targetPath, mode: form.mode };
    if (form.scope === "global" && canEditGlobal && onUpdateGlobalDirs) {
      const next = [...globalDirs];
      const existingIdx = next.findIndex((d) => d.path === targetPath);
      if (existingIdx >= 0) next[existingIdx] = entry;
      else next.push(entry);
      onUpdateGlobalDirs(next);
    } else {
      const next = [...sessionDirs];
      const existingIdx = next.findIndex((d) => d.path === targetPath);
      if (existingIdx >= 0) next[existingIdx] = entry;
      else next.push(entry);
      onUpdateSessionDirs(next);
    }
    setErrorText("");
    setAddForm(null);
  };

  useRawSpecialKeys({
    isActive,
    onCtrlEnter: () => {
      if (editingPrimary) {
        submitPrimary();
      } else if (addForm) {
        submitAddForm(addForm);
      }
    },
  });

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;

      // Primary workspace inline editor
      if (editingPrimary) {
        if (key.escape) {
          setEditingPrimary(false);
          setErrorText("");
          return;
        }
        if (key.return || isCtrlEnterKey(input, key)) {
          submitPrimary();
          return;
        }
        if (key.ctrl && input === "v") {
          const reader = onReadClipboard ?? readClipboard;
          reader()
            .then((clip) => {
              if (clip) insertIntoPrimary(clip);
            })
            .catch(() => {});
          return;
        }
        if (key.ctrl && input === "u") {
          setPrimaryDraft("");
          setPrimaryCursor(0);
          setErrorText("");
          return;
        }
        if (key.home || (key.ctrl && input === "a")) {
          setPrimaryCursor(0);
          return;
        }
        if (key.end || (key.ctrl && input === "e")) {
          setPrimaryCursor(primaryDraft.length);
          return;
        }
        if (key.leftArrow) {
          setPrimaryCursor((c) => Math.max(0, c - 1));
          return;
        }
        if (key.rightArrow) {
          setPrimaryCursor((c) => Math.min(primaryDraft.length, c + 1));
          return;
        }
        if (key.backspace || key.delete) {
          if (primaryCursor > 0) {
            setPrimaryDraft((prev) => prev.slice(0, primaryCursor - 1) + prev.slice(primaryCursor));
            setPrimaryCursor((c) => c - 1);
            setErrorText("");
          }
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          insertIntoPrimary(input);
        }
        return;
      }

      // Inline add-directory form captures ALL printable keys
      if (addForm) {
        if (key.escape) {
          setAddForm(null);
          setErrorText("");
          return;
        }
        if (isCtrlEnterKey(input, key)) {
          submitAddForm(addForm);
          return;
        }
        if (key.tab && key.shift) {
          setAddForm({ ...addForm, fieldIdx: (addForm.fieldIdx + maxFields - 1) % maxFields });
          return;
        }
        if (key.tab || key.downArrow) {
          setAddForm({ ...addForm, fieldIdx: (addForm.fieldIdx + 1) % maxFields });
          return;
        }
        if (key.upArrow) {
          setAddForm({ ...addForm, fieldIdx: (addForm.fieldIdx + maxFields - 1) % maxFields });
          return;
        }
        if (key.return) {
          if (addForm.fieldIdx === maxFields - 1) {
            submitAddForm(addForm);
          } else {
            setAddForm({ ...addForm, fieldIdx: (addForm.fieldIdx + 1) % maxFields });
          }
          return;
        }
        if (addForm.fieldIdx === 1) {
          if (key.leftArrow || key.rightArrow || input === "h" || input === "l" || input === " ") {
            setAddForm({ ...addForm, mode: addForm.mode === "rw" ? "ro" : "rw" });
          }
          return;
        }
        if (addForm.fieldIdx === 2 && canEditGlobal) {
          if (key.leftArrow || key.rightArrow || input === "h" || input === "l" || input === " ") {
            setAddForm({ ...addForm, scope: addForm.scope === "session" ? "global" : "session" });
          }
          return;
        }
        if (key.ctrl && input === "v") {
          const reader = onReadClipboard ?? readClipboard;
          reader()
            .then((clip) => {
              if (clip) insertIntoAddPath(clip);
            })
            .catch(() => {});
          return;
        }
        if (key.ctrl && input === "u") {
          setAddForm({ ...addForm, pathValue: "", cursor: 0 });
          setErrorText("");
          return;
        }
        if (key.home || (key.ctrl && input === "a")) {
          setAddForm({ ...addForm, cursor: 0 });
          return;
        }
        if (key.end || (key.ctrl && input === "e")) {
          setAddForm({ ...addForm, cursor: addForm.pathValue.length });
          return;
        }
        if (key.leftArrow) {
          setAddForm({ ...addForm, cursor: Math.max(0, addForm.cursor - 1) });
          return;
        }
        if (key.rightArrow) {
          setAddForm({ ...addForm, cursor: Math.min(addForm.pathValue.length, addForm.cursor + 1) });
          return;
        }
        if (key.backspace || key.delete) {
          if (addForm.cursor > 0) {
            setAddForm({
              ...addForm,
              pathValue: addForm.pathValue.slice(0, addForm.cursor - 1) + addForm.pathValue.slice(addForm.cursor),
              cursor: addForm.cursor - 1,
            });
            setErrorText("");
          }
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          insertIntoAddPath(input);
        }
        return;
      }

      // Main list mode
      if (key.escape) {
        onClose();
        return;
      }
      if (key.downArrow || input === "j") {
        if (entries.length > 0) setSelectedIdx((i) => (i + 1) % entries.length);
        return;
      }
      if (key.upArrow || input === "k") {
        if (entries.length > 0) setSelectedIdx((i) => (i - 1 + entries.length) % entries.length);
        return;
      }
      if (input === "p") {
        setErrorText("");
        setPrimaryDraft(primaryWorkspace);
        setPrimaryCursor(primaryWorkspace.length);
        setEditingPrimary(true);
        return;
      }
      if (input === "a") {
        setErrorText("");
        setAddForm({
          pathValue: "",
          cursor: 0,
          mode: "rw",
          scope: "session",
          fieldIdx: 0,
        });
        return;
      }
      const selected = entries[clampedIdx];
      if (!selected) return;
      if (input === "m" || input === " ") {
        const nextMode: "rw" | "ro" = (selected.dir.mode ?? "rw") === "ro" ? "rw" : "ro";
        if (selected.scope === "global" && onUpdateGlobalDirs) {
          const next = globalDirs.map((d, i) => (i === selected.index ? { ...d, mode: nextMode } : d));
          onUpdateGlobalDirs(next);
        } else if (selected.scope === "session") {
          const next = sessionDirs.map((d, i) => (i === selected.index ? { ...d, mode: nextMode } : d));
          onUpdateSessionDirs(next);
        }
        return;
      }
      if (input === "x" || key.delete) {
        if (selected.scope === "global" && onUpdateGlobalDirs) {
          onUpdateGlobalDirs(globalDirs.filter((_, i) => i !== selected.index));
        } else if (selected.scope === "session") {
          onUpdateSessionDirs(sessionDirs.filter((_, i) => i !== selected.index));
        }
      }
    },
    { isActive },
  );

  return (
    <Box
      flexDirection="column"
      borderStyle="round"
      borderColor={th.border}
      paddingX={2}
      paddingY={1}
      width={boxWidth}
    >
      <Text bold color={th.text}>
        {title}
      </Text>

      <Box marginTop={1} flexDirection="column">
        <Text bold color={th.gold}>
          Primary Workspace (rw)
        </Text>
        {editingPrimary ? (
          <Box
            borderStyle="single"
            borderColor={errorText ? th.error : th.gold}
            paddingX={1}
            width={Math.max(24, contentWidth)}
          >
            <PaintedInput
              value={primaryDraft}
              cursor={primaryCursor}
              placeholder="/path/to/project"
              focused={isActive && editingPrimary}
              maxWidth={Math.max(18, contentWidth - 4)}
              maxLines={1}
            />
          </Box>
        ) : (
          <Text color={th.text}>
            {"  "}
            {truncateText(shortenHome(primaryWorkspace), Math.max(18, contentWidth - 2))}
            <Text color={th.readOnly}>{"  [p edit]"}</Text>
          </Text>
        )}
      </Box>

      <Box marginTop={1} flexDirection="column">
        <Text bold color={th.info}>
          Context &amp; Bubblewrap Sandbox Dirs ({entries.length})
        </Text>
        {entries.length === 0 ? (
          <Text color={th.readOnly}>
            {"  No extra directories mounted. Press a to add one."}
          </Text>
        ) : (
          entries.slice(0, 8).map((entry, idx) => {
            const active = !editingPrimary && !addForm && idx === clampedIdx;
            const mode = entry.dir.mode === "ro" ? "ro" : "rw";
            const badgeColor = mode === "ro" ? th.info : th.gold;
            return (
              <Text
                key={`${entry.scope}-${entry.dir.path}`}
                backgroundColor={active ? th.activeBg : undefined}
                color={active ? th.text : th.subtext}
                bold={active}
              >
                {active ? "▸ " : "  "}
                <Text color={badgeColor}>{`[${mode}]`}</Text>
                {" "}
                {truncateText(shortenHome(entry.dir.path), Math.max(14, contentWidth - 20))}
                <Text color={th.readOnly}>{` (${entry.scope})`}</Text>
              </Text>
            );
          })
        )}
      </Box>

      {addForm && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="single"
          borderColor={th.gold}
          paddingX={1}
        >
          <Text bold color={th.gold}>
            Add Directory
          </Text>
          <Box>
            <Text
              color={addForm.fieldIdx === 0 ? th.text : th.subtext}
              bold={addForm.fieldIdx === 0}
            >
              {addForm.fieldIdx === 0 ? "▸ Path    " : "  Path    "}
            </Text>
            {addForm.fieldIdx === 0 ? (
              <PaintedInput
                value={addForm.pathValue}
                cursor={addForm.cursor}
                placeholder="/path/to/dir or ~/notes"
                focused={isActive && addForm.fieldIdx === 0}
                maxWidth={Math.max(14, contentWidth - 16)}
                maxLines={1}
              />
            ) : (
              <Text color={th.subtext}>
                {truncateText(addForm.pathValue || "(empty)", Math.max(14, contentWidth - 16))}
              </Text>
            )}
          </Box>
          <Text
            color={addForm.fieldIdx === 1 ? th.text : th.subtext}
            backgroundColor={addForm.fieldIdx === 1 ? th.activeBg : undefined}
            bold={addForm.fieldIdx === 1}
          >
            {addForm.fieldIdx === 1 ? "▸ " : "  "}
            {"Access  "}
            <Text color={addForm.mode === "ro" ? th.info : th.gold}>
              {`‹ ${addForm.mode} ›`}
            </Text>
          </Text>
          {canEditGlobal && (
            <Text
              color={addForm.fieldIdx === 2 ? th.text : th.subtext}
              backgroundColor={addForm.fieldIdx === 2 ? th.activeBg : undefined}
              bold={addForm.fieldIdx === 2}
            >
              {addForm.fieldIdx === 2 ? "▸ " : "  "}
              {"Scope   "}
              <Text color={th.text}>{`‹ ${addForm.scope} ›`}</Text>
            </Text>
          )}
          <Text color={th.readOnly}>Tab field · h/l toggle · Ctrl+Enter add · Esc cancel</Text>
        </Box>
      )}

      <AlertBlock message={errorText} severity="error" />

      <Box marginTop={1} justifyContent="space-between" flexWrap="wrap">
        <Text color={th.readOnly}>
          {editingPrimary
            ? "Enter apply · Ctrl+V paste · Esc cancel"
            : addForm
              ? "Ctrl+Enter add directory · Esc cancel"
              : "p workspace · a add · m/Space rw/ro · x/Del rm"}
        </Text>
        <AppButton label="Esc Close" variant="secondary" />
      </Box>
    </Box>
  );
}
