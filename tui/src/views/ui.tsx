import { Box, Text, useInput } from "ink";
import React, { useEffect, useState } from "react";
import { isCtrlEnterKey, useRawSpecialKeys } from "./keys.js";
import { iconGlyph, truncateText, useIcons, useTheme } from "./theme.js";

export type ButtonVariant = "primary" | "danger" | "secondary";

export function AppButton({
  label,
  variant = "secondary",
  focused = false,
  disabled = false,
}: {
  label: string;
  variant?: ButtonVariant;
  focused?: boolean;
  disabled?: boolean;
}): React.ReactElement {
  const th = useTheme();
  let bg = th.buttonSecondaryBg;
  let fg = th.buttonSecondaryFg;
  if (disabled) {
    bg = th.pillBg;
    fg = th.readOnly;
  } else if (focused) {
    bg = variant === "danger" ? th.buttonDangerBg : th.buttonFocusBg;
    fg = variant === "danger" ? th.buttonDangerFg : th.buttonFocusFg;
  } else if (variant === "primary") {
    bg = th.buttonPrimaryBg;
    fg = th.buttonPrimaryFg;
  } else if (variant === "danger") {
    bg = th.buttonDangerBg;
    fg = th.buttonDangerFg;
  }
  return (
    <Text color={fg} backgroundColor={bg} bold={focused && !disabled} dimColor={disabled}>
      {` ${label} `}
    </Text>
  );
}

export function AlertBlock({
  message,
  severity = "error",
}: {
  message?: string | null;
  severity?: "error" | "info";
}): React.ReactElement | null {
  const th = useTheme();
  if (!message || !message.trim()) return null;
  return (
    <Box marginTop={1} paddingX={1}>
      <Text color={severity === "error" ? th.error : th.info}>{message}</Text>
    </Box>
  );
}

export function ScrollRail({
  totalRows,
  viewportRows,
  scrollTop,
}: {
  totalRows: number;
  viewportRows: number;
  scrollTop: number;
}): React.ReactElement | null {
  const th = useTheme();
  if (viewportRows <= 0 || totalRows <= viewportRows) return null;
  const trackRows = Math.max(1, viewportRows - 2);
  const thumbSize = Math.max(1, Math.round((viewportRows / totalRows) * trackRows));
  const maxScroll = Math.max(1, totalRows - viewportRows);
  const ratio = Math.max(0, Math.min(1, scrollTop / maxScroll));
  const thumbStart = Math.round(ratio * Math.max(0, trackRows - thumbSize));

  const lines: string[] = [];
  if (viewportRows >= 3) {
    lines.push("▲");
    for (let i = 0; i < trackRows; i++) {
      lines.push(i >= thumbStart && i < thumbStart + thumbSize ? "█" : "│");
    }
    lines.push("▼");
  } else {
    for (let i = 0; i < viewportRows; i++) {
      lines.push(i === thumbStart ? "█" : "│");
    }
  }

  return (
    <Box flexDirection="column" width={1} flexShrink={0}>
      {lines.map((ch, idx) => (
        <Text key={idx} color={ch === "█" ? th.subtext : th.border}>
          {ch}
        </Text>
      ))}
    </Box>
  );
}

const SPINNER_FRAMES = ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"];

export function InlineSpinner({
  label,
  color,
}: {
  label: string;
  color?: string;
}): React.ReactElement {
  const th = useTheme();
  const [frame, setFrame] = useState(0);
  useEffect(() => {
    const timer = setInterval(() => {
      setFrame((f) => (f + 1) % SPINNER_FRAMES.length);
    }, 80);
    return () => clearInterval(timer);
  }, []);
  return (
    <Text color={color ?? th.readOnly}>
      {SPINNER_FRAMES[frame] ?? "⠋"} {label}
    </Text>
  );
}

export function LoadStateBox({
  state,
  loadingLabel = "Loading…",
  emptyTitle = "Nothing here yet",
  emptyHint,
  errorText,
  height = 8,
  children,
}: {
  state: "loading" | "empty" | "failed" | "content";
  loadingLabel?: string;
  emptyTitle?: string;
  emptyHint?: string;
  errorText?: string;
  height?: number;
  children?: React.ReactNode;
}): React.ReactElement {
  const th = useTheme();
  const [showSpinner, setShowSpinner] = useState(false);

  useEffect(() => {
    if (state !== "loading") {
      setShowSpinner(false);
      return;
    }
    const timer = setTimeout(() => setShowSpinner(true), 150);
    return () => clearTimeout(timer);
  }, [state]);

  if (state === "content") {
    return <>{children}</>;
  }

  return (
    <Box
      flexDirection="column"
      alignItems="center"
      justifyContent="center"
      minHeight={Math.max(4, height)}
    >
      {state === "loading" && showSpinner ? (
        <InlineSpinner label={loadingLabel} color={th.readOnly} />
      ) : state === "empty" ? (
        <>
          <Text color={th.readOnly}>{emptyTitle}</Text>
          {emptyHint ? <Text color={th.muted}>{emptyHint}</Text> : null}
        </>
      ) : state === "failed" ? (
        <>
          <Text color={th.error}>{errorText || "Load failed"}</Text>
          <Text color={th.muted}>R retry</Text>
        </>
      ) : null}
    </Box>
  );
}

export function PaintedInput({
  value,
  cursor,
  placeholder = "",
  focused = true,
  prefix = "",
  prefixColor,
}: {
  value: string;
  cursor: number;
  placeholder?: string;
  focused?: boolean;
  prefix?: string;
  prefixColor?: string;
}): React.ReactElement {
  const th = useTheme();
  const clamped = Math.max(0, Math.min(value.length, cursor));

  if (!value) {
    if (!focused) {
      return (
        <Text>
          {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
          <Text color={th.readOnly}>{placeholder}</Text>
        </Text>
      );
    }
    return (
      <Text>
        {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
        <Text color={th.cursorFg} backgroundColor={th.cursorBg}>
          {placeholder[0] ?? " "}
        </Text>
        <Text color={th.readOnly}>{placeholder.slice(1)}</Text>
      </Text>
    );
  }

  if (!focused) {
    return (
      <Text>
        {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
        <Text color={th.text}>{value}</Text>
      </Text>
    );
  }

  const before = value.slice(0, clamped);
  const under = value[clamped] ?? " ";
  const after = clamped < value.length ? value.slice(clamped + 1) : "";
  return (
    <Text>
      {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
      <Text color={th.text}>{before}</Text>
      <Text color={th.cursorFg} backgroundColor={th.cursorBg}>
        {under}
      </Text>
      <Text color={th.text}>{after}</Text>
    </Text>
  );
}

export function AppStatusBar({
  width,
  focusRegion,
  messageText,
  messageSeverity = "info",
  restingText = "",
  chordText = "",
  unreadErrors = 0,
  themeName,
}: {
  width: number;
  focusRegion: string;
  messageText?: string | null;
  messageSeverity?: "info" | "error";
  restingText?: string;
  chordText?: string;
  unreadErrors?: number;
  themeName: string;
}): React.ReactElement {
  const th = useTheme();
  const icons = useIcons();
  const rightPlain =
    (unreadErrors > 0 ? `${iconGlyph("warn", icons)}${unreadErrors}  •  ` : "") +
    `${themeName}  •  Press F1 for help`;
  const leftBudget = Math.max(12, width - rightPlain.length - 4);
  const body = chordText || messageText || restingText;
  const maxBody = Math.max(0, leftBudget - focusRegion.length - 5);
  const clippedBody = body ? truncateText(body, maxBody) : "";
  const bodyColor = chordText
    ? th.gold
    : messageText
      ? messageSeverity === "error"
        ? th.error
        : th.info
      : th.statusFg;

  return (
    <Box width={width} backgroundColor={th.statusBg} justifyContent="space-between" paddingX={1}>
      <Box flexShrink={1}>
        <Text color={th.text} backgroundColor={th.statusBg} bold>
          {focusRegion}
        </Text>
        {clippedBody ? (
          <Text backgroundColor={th.statusBg}>
            <Text color={th.readOnly} backgroundColor={th.statusBg}>{"  •  "}</Text>
            <Text color={bodyColor} backgroundColor={th.statusBg}>{clippedBody}</Text>
          </Text>
        ) : null}
      </Box>
      <Box flexShrink={0}>
        {unreadErrors > 0 && (
          <Text color={th.error} backgroundColor={th.statusBg} bold>
            {iconGlyph("warn", icons)}
            {unreadErrors}
            <Text color={th.readOnly} backgroundColor={th.statusBg}>{"  •  "}</Text>
          </Text>
        )}
        <Text color={th.statusFg} backgroundColor={th.statusBg}>
          {themeName}
          <Text color={th.readOnly} backgroundColor={th.statusBg}>{"  •  "}</Text>
          Press F1 for help
        </Text>
      </Box>
    </Box>
  );
}

export interface ConfirmAction {
  id: string;
  label: string;
  variant: ButtonVariant;
  keyChar?: string; // single letter shortcut (case-insensitive)
  isConfirm?: boolean; // Ctrl+Enter triggers this
  isCancel?: boolean; // Esc triggers this
}

/**
 * MentalDesk ConfirmDialog:
 * - Ctrl+Enter runs the single confirm action.
 * - Esc runs cancel.
 * - Enter does NOTHING (never presses a focused button!).
 * - Left/Right or Tab cycles buttons; Space presses the focused button.
 * - Focus NEVER starts on a danger button.
 * - No hint row; all keys live on the filled-block button labels.
 */
export function ConfirmDialog({
  title,
  lines,
  actions,
  alertMessage,
  alertSeverity = "error",
  busy = false,
  isActive,
  onAction,
}: {
  title: string;
  lines: string[];
  actions: ConfirmAction[];
  alertMessage?: string | null;
  alertSeverity?: "error" | "info";
  busy?: boolean;
  isActive: boolean;
  onAction: (actionId: string) => void;
}): React.ReactElement {
  const th = useTheme();
  const initialFocus = (() => {
    const safeIdx = actions.findIndex((a) => a.variant !== "danger");
    return safeIdx >= 0 ? safeIdx : 0;
  })();
  const [focusIdx, setFocusIdx] = useState(initialFocus);

  const confirmAction = actions.find((a) => a.isConfirm);
  const cancelAction = actions.find((a) => a.isCancel);

  useRawSpecialKeys({
    isActive: isActive && !busy,
    onCtrlEnter: () => {
      if (confirmAction) onAction(confirmAction.id);
    },
  });

  useInput(
    (input, key) => {
      if (!isActive || busy) return;
      if (key.escape) {
        if (cancelAction) onAction(cancelAction.id);
        return;
      }
      if (isCtrlEnterKey(input, key)) {
        if (confirmAction) onAction(confirmAction.id);
        return;
      }
      if (key.return) {
        // MentalDesk invariant: Enter never confirms dialogs or triggers buttons.
        return;
      }
      if (key.leftArrow || (key.tab && key.shift)) {
        setFocusIdx((i) => (i - 1 + actions.length) % actions.length);
        return;
      }
      if (key.rightArrow || key.tab) {
        setFocusIdx((i) => (i + 1) % actions.length);
        return;
      }
      if (input === " ") {
        const target = actions[focusIdx];
        if (target) onAction(target.id);
        return;
      }
      if (input.length === 1 && !key.ctrl && !key.meta) {
        const low = input.toLowerCase();
        const match = actions.find((a) => a.keyChar && a.keyChar.toLowerCase() === low);
        if (match) onAction(match.id);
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
      width={68}
    >
      <Text bold color={th.text}>
        {title}
      </Text>
      <Box flexDirection="column" marginTop={1}>
        {lines.map((line, i) => (
          <Text key={i} color={th.subtext}>
            {line}
          </Text>
        ))}
      </Box>
      <Box marginTop={1} justifyContent="flex-end" gap={2}>
        {actions.map((a, i) => (
          <AppButton
            key={a.id}
            label={a.label}
            variant={a.variant}
            focused={i === focusIdx}
            disabled={busy && a.isConfirm}
          />
        ))}
      </Box>
      <AlertBlock message={alertMessage} severity={alertSeverity} />
    </Box>
  );
}
