import { Box, Text, useInput } from "ink";
import React, { useState } from "react";
import { normalizePastedText, readClipboard } from "./clipboard.js";
import { usePasteListener } from "./keys.js";
import { isMouseSequence } from "./mouse.js";
import { useTheme } from "./theme.js";
import { AlertBlock, AppButton, PaintedInput } from "./ui.js";

export interface RenameDialogProps {
  initialTitle: string;
  canAutoGenerate?: boolean;
  maxWidth?: number;
  isActive: boolean;
  onReadClipboard?: () => Promise<string | null>;
  onSave: (title: string) => void;
  onAutoName: () => void;
  onCancel: () => void;
}

export function RenameDialog({
  initialTitle,
  canAutoGenerate = true,
  maxWidth = 80,
  isActive,
  onReadClipboard,
  onSave,
  onAutoName,
  onCancel,
}: RenameDialogProps): React.ReactElement {
  const th = useTheme();
  const [value, setValue] = useState(initialTitle);
  const [cursor, setCursor] = useState(initialTitle.length);
  const [errorText, setErrorText] = useState("");
  const boxWidth = Math.max(36, Math.min(72, maxWidth - 4));

  const insertText = (raw: string) => {
    const clean = normalizePastedText(raw, true);
    if (!clean) return;
    setErrorText("");
    setValue((prev) => prev.slice(0, cursor) + clean + prev.slice(cursor));
    setCursor((c) => c + clean.length);
  };

  usePasteListener(isActive, insertText);

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;
      if (key.escape) {
        onCancel();
        return;
      }
      if (key.meta && input.toLowerCase() === "a" && canAutoGenerate) {
        setErrorText("");
        onAutoName();
        return;
      }
      if (key.ctrl && input === "v") {
        const reader = onReadClipboard ?? readClipboard;
        reader()
          .then((clip) => {
            if (clip) insertText(clip);
          })
          .catch(() => {});
        return;
      }
      if (key.return) {
        const trimmed = value.trim();
        if (!trimmed) {
          setErrorText(
            canAutoGenerate
              ? "Name cannot be empty — press Alt+A to auto-name"
              : "Name cannot be empty",
          );
          return;
        }
        onSave(trimmed);
        return;
      }
      if (key.ctrl && input === "u") {
        setErrorText("");
        setValue("");
        setCursor(0);
        return;
      }
      if (key.home || (key.ctrl && input === "a")) {
        setCursor(0);
        return;
      }
      if (key.end || (key.ctrl && input === "e")) {
        setCursor(value.length);
        return;
      }
      if (key.leftArrow) {
        setCursor((c) => Math.max(0, c - 1));
        return;
      }
      if (key.rightArrow) {
        setCursor((c) => Math.min(value.length, c + 1));
        return;
      }
      if (key.backspace || key.delete) {
        if (cursor > 0) {
          setErrorText("");
          setValue((prev) => prev.slice(0, cursor - 1) + prev.slice(cursor));
          setCursor((c) => c - 1);
        }
        return;
      }
      if (input && !key.ctrl && !key.meta) {
        insertText(input);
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
        Rename session
      </Text>

      <Box
        marginTop={1}
        borderStyle="single"
        borderColor={errorText ? th.error : th.gold}
        paddingX={1}
        width={Math.max(24, boxWidth - 6)}
      >
        <PaintedInput
          value={value}
          cursor={cursor}
          placeholder="Enter a session name"
          focused={isActive}
          maxWidth={Math.max(18, boxWidth - 10)}
          maxLines={1}
        />
      </Box>

      <AlertBlock message={errorText} severity="error" />

      <Box marginTop={1} justifyContent="flex-end" gap={2} flexWrap="wrap">
        <AppButton label="Enter Save" variant="primary" />
        {canAutoGenerate && <AppButton label="Alt+A Auto-name" variant="secondary" />}
        <AppButton label="Esc Cancel" variant="secondary" />
      </Box>
    </Box>
  );
}
