import { Box, Text, useInput } from "ink";
import React, { useEffect, useState } from "react";
import { isCtrlEnterKey, useRawSpecialKeys } from "./keys.js";
import { isMouseSequence, type MouseEvent } from "./mouse.js";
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

export interface ScrollRailMetrics {
  hasArrows: boolean;
  trackRows: number;
  thumbSize: number;
  thumbStart: number;
  maxScroll: number;
}

export interface ScrollbarDragState {
  active: boolean;
  grabOffset: number;
}

export interface ScrollbarGeometry {
  railCol: number;
  railTopRow: number;
  totalRows: number;
  viewportRows: number;
  scrollTop: number;
  colSlack?: number;
}

export interface ScrollbarMouseResult {
  handled: boolean;
  nextDrag: ScrollbarDragState;
  nextScrollTop?: number;
}

export const IDLE_SCROLLBAR_DRAG: ScrollbarDragState = { active: false, grabOffset: 0 };

/**
 * Shared scrollbar geometry used by both ScrollRail rendering and mouse hit-testing.
 */
export function computeScrollRailMetrics(
  totalRows: number,
  viewportRows: number,
  scrollTop: number,
): ScrollRailMetrics | null {
  if (viewportRows <= 0 || totalRows <= viewportRows) return null;
  const hasArrows = viewportRows >= 3;
  const trackRows = hasArrows ? viewportRows - 2 : viewportRows;
  const thumbSize = Math.max(
    1,
    Math.min(trackRows, Math.round((viewportRows / totalRows) * trackRows)),
  );
  const maxScroll = Math.max(1, totalRows - viewportRows);
  const ratio = Math.max(0, Math.min(1, scrollTop / maxScroll));
  const thumbStart = Math.round(ratio * Math.max(0, trackRows - thumbSize));
  return { hasArrows, trackRows, thumbSize, thumbStart, maxScroll };
}

/**
 * Pure mouse hit-test and drag state machine for ScrollRail.
 * Handles arrow clicks, track jump + drag, thumb grab + drag (tolerant of horizontal drift),
 * and release cleanup.
 */
export function handleScrollbarMouseEvent(
  ev: MouseEvent,
  drag: ScrollbarDragState,
  geom: ScrollbarGeometry,
): ScrollbarMouseResult {
  const metrics = computeScrollRailMetrics(geom.totalRows, geom.viewportRows, geom.scrollTop);
  if (!metrics) {
    return { handled: false, nextDrag: IDLE_SCROLLBAR_DRAG };
  }

  const thumbStartToScrollTop = (targetThumbStart: number): number => {
    const travel = Math.max(0, metrics.trackRows - metrics.thumbSize);
    if (travel === 0) {
      return targetThumbStart <= 0 ? 0 : metrics.maxScroll;
    }
    const clamped = Math.max(0, Math.min(travel, targetThumbStart));
    return Math.round((clamped / travel) * metrics.maxScroll);
  };

  if (ev.kind === "release") {
    return drag.active
      ? { handled: true, nextDrag: IDLE_SCROLLBAR_DRAG }
      : { handled: false, nextDrag: drag };
  }

  if (ev.kind === "drag") {
    if (!drag.active || ev.button !== "left") {
      return { handled: false, nextDrag: drag };
    }
    const trackTopRow = geom.railTopRow + (metrics.hasArrows ? 1 : 0);
    const localTrackRow = ev.row - trackTopRow;
    return {
      handled: true,
      nextDrag: drag,
      nextScrollTop: thumbStartToScrollTop(localTrackRow - drag.grabOffset),
    };
  }

  if (ev.kind === "press" && ev.button === "left") {
    const slack = geom.colSlack ?? 1;
    const localRow = ev.row - geom.railTopRow;
    if (
      ev.col < geom.railCol - slack ||
      ev.col > geom.railCol + slack ||
      localRow < 0 ||
      localRow >= geom.viewportRows
    ) {
      return { handled: false, nextDrag: IDLE_SCROLLBAR_DRAG };
    }
    if (metrics.hasArrows && localRow === 0) {
      return {
        handled: true,
        nextDrag: IDLE_SCROLLBAR_DRAG,
        nextScrollTop: Math.max(0, geom.scrollTop - 1),
      };
    }
    if (metrics.hasArrows && localRow === geom.viewportRows - 1) {
      return {
        handled: true,
        nextDrag: IDLE_SCROLLBAR_DRAG,
        nextScrollTop: Math.min(metrics.maxScroll, geom.scrollTop + 1),
      };
    }
    const localTrackRow = metrics.hasArrows ? localRow - 1 : localRow;
    if (
      localTrackRow >= metrics.thumbStart &&
      localTrackRow < metrics.thumbStart + metrics.thumbSize
    ) {
      return {
        handled: true,
        nextDrag: { active: true, grabOffset: localTrackRow - metrics.thumbStart },
      };
    }
    const grabOffset = Math.floor(metrics.thumbSize / 2);
    return {
      handled: true,
      nextDrag: { active: true, grabOffset },
      nextScrollTop: thumbStartToScrollTop(localTrackRow - grabOffset),
    };
  }

  return { handled: false, nextDrag: drag };
}

/**
 * Maps a desired list scrollTop back to a selected row index when a view derives
 * scrollTop via Math.max(0, Math.min(totalRows - viewportRows, idx - Math.floor(viewportRows / 2))).
 */
export function scrollTopToSelectedIndex(
  nextScrollTop: number,
  totalRows: number,
  viewportRows: number,
): number {
  if (totalRows <= 0) return 0;
  const maxScroll = Math.max(0, totalRows - viewportRows);
  if (nextScrollTop <= 0) return 0;
  if (nextScrollTop >= maxScroll) return Math.max(0, totalRows - 1);
  return Math.min(totalRows - 1, nextScrollTop + Math.floor(viewportRows / 2));
}

export function ScrollRail({
  totalRows,
  viewportRows,
  scrollTop,
  dragging = false,
}: {
  totalRows: number;
  viewportRows: number;
  scrollTop: number;
  dragging?: boolean;
}): React.ReactElement | null {
  const th = useTheme();
  const metrics = computeScrollRailMetrics(totalRows, viewportRows, scrollTop);
  if (!metrics) return null;

  const lines: string[] = [];
  if (metrics.hasArrows) {
    lines.push("▲");
    for (let i = 0; i < metrics.trackRows; i++) {
      lines.push(i >= metrics.thumbStart && i < metrics.thumbStart + metrics.thumbSize ? "█" : "│");
    }
    lines.push("▼");
  } else {
    for (let i = 0; i < viewportRows; i++) {
      lines.push(i === metrics.thumbStart ? "█" : "│");
    }
  }

  return (
    <Box flexDirection="column" width={1} flexShrink={0}>
      {lines.map((ch, idx) => {
        const isThumb = ch === "█";
        return (
          <Text
            key={idx}
            color={isThumb ? (dragging ? th.gold : th.subtext) : th.border}
            bold={isThumb && dragging}
          >
            {ch}
          </Text>
        );
      })}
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
          <Text color={th.muted}>r retry</Text>
        </>
      ) : null}
    </Box>
  );
}

interface VisualLine {
  text: string;
  startOffset: number;
  endOffset: number; // exclusive index in source value
  isFirst: boolean;
}

function wrapLogicalLines(value: string, textWidth: number): VisualLine[] {
  const lines: VisualLine[] = [];
  const cap = Math.max(8, textWidth);
  let pos = 0;
  let first = true;
  const parts = value.split("\n");
  for (let i = 0; i < parts.length; i++) {
    const seg = parts[i]!;
    if (seg.length === 0) {
      lines.push({ text: "", startOffset: pos, endOffset: pos, isFirst: first });
      first = false;
    } else {
      for (let off = 0; off < seg.length; off += cap) {
        const slice = seg.slice(off, off + cap);
        lines.push({
          text: slice,
          startOffset: pos + off,
          endOffset: pos + off + slice.length,
          isFirst: first,
        });
        first = false;
      }
    }
    pos += seg.length + 1;
  }
  return lines;
}

/**
 * Counts how many visual rows PaintedInput will occupy (bounded to maxLines).
 */
export function countPaintedInputLines(
  value: string,
  prefixLength: number,
  maxWidth?: number,
  maxLines = 6,
): number {
  if (!value) return 1;
  const textWidth = maxWidth ? Math.max(8, maxWidth - prefixLength) : Math.max(8, value.length + 1);
  return Math.max(1, Math.min(maxLines, wrapLogicalLines(value, textWidth).length));
}

/**
 * Multi-line-capable text input with a non-blinking solid block caret that wraps
 * strictly within maxWidth and windows vertically to maxLines so the composer box never blows out.
 */
export function PaintedInput({
  value,
  cursor,
  placeholder = "",
  focused = true,
  prefix = "",
  prefixColor,
  maxWidth,
  maxLines = 6,
}: {
  value: string;
  cursor: number;
  placeholder?: string;
  focused?: boolean;
  prefix?: string;
  prefixColor?: string;
  maxWidth?: number;
  maxLines?: number;
}): React.ReactElement {
  const th = useTheme();
  const clamped = Math.max(0, Math.min(value.length, cursor));
  const contPrefix = " ".repeat(prefix.length);

  if (!value) {
    const shownPh = maxWidth && maxWidth > 4 ? truncateText(placeholder, Math.max(4, maxWidth - prefix.length)) : placeholder;
    if (!focused) {
      return (
        <Text>
          {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
          <Text color={th.readOnly}>{shownPh}</Text>
        </Text>
      );
    }
    return (
      <Text>
        {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
        <Text color={th.cursorFg} backgroundColor={th.cursorBg}>
          {shownPh[0] ?? " "}
        </Text>
        <Text color={th.readOnly}>{shownPh.slice(1)}</Text>
      </Text>
    );
  }

  const textWidth = maxWidth ? Math.max(8, maxWidth - prefix.length) : Math.max(8, value.length + 1);
  const vLines = wrapLogicalLines(value, textWidth);

  let caretLineIdx = vLines.length - 1;
  for (let i = 0; i < vLines.length; i++) {
    const ln = vLines[i]!;
    const isLast = i === vLines.length - 1;
    if (clamped >= ln.startOffset && (clamped < ln.endOffset || (clamped === ln.endOffset && (isLast || value[clamped] === "\n")))) {
      caretLineIdx = i;
      break;
    }
  }

  if (vLines.length === 1) {
    const ln = vLines[0]!;
    const rel = Math.max(0, Math.min(ln.text.length, clamped - ln.startOffset));
    if (!focused) {
      return (
        <Text>
          {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
          <Text color={th.text}>{ln.text}</Text>
        </Text>
      );
    }
    const before = ln.text.slice(0, rel);
    const under = ln.text[rel] ?? " ";
    const after = rel < ln.text.length ? ln.text.slice(rel + 1) : "";
    return (
      <Text>
        {prefix ? <Text color={prefixColor ?? th.gold} bold>{prefix}</Text> : null}
        <Text color={th.text}>{before}</Text>
        <Text color={th.cursorFg} backgroundColor={th.cursorBg}>{under}</Text>
        <Text color={th.text}>{after}</Text>
      </Text>
    );
  }

  const safeMaxLines = Math.max(1, maxLines);
  const winStart =
    vLines.length > safeMaxLines
      ? Math.max(0, Math.min(vLines.length - safeMaxLines, caretLineIdx - safeMaxLines + 1))
      : 0;
  const shownLines = vLines.slice(winStart, winStart + safeMaxLines);

  return (
    <Box flexDirection="column">
      {shownLines.map((ln, localIdx) => {
        const idx = winStart + localIdx;
        const pfx = ln.isFirst ? prefix : contPrefix;
        const pColor = ln.isFirst ? (prefixColor ?? th.gold) : th.muted;
        if (!focused || idx !== caretLineIdx) {
          return (
            <Text key={idx}>
              {pfx ? <Text color={pColor} bold={ln.isFirst}>{pfx}</Text> : null}
              <Text color={th.text}>{ln.text || " "}</Text>
            </Text>
          );
        }
        const rel = Math.max(0, Math.min(ln.text.length, clamped - ln.startOffset));
        const before = ln.text.slice(0, rel);
        const under = ln.text[rel] ?? " ";
        const after = rel < ln.text.length ? ln.text.slice(rel + 1) : "";
        return (
          <Text key={idx}>
            {pfx ? <Text color={pColor} bold={ln.isFirst}>{pfx}</Text> : null}
            <Text color={th.text}>{before}</Text>
            <Text color={th.cursorFg} backgroundColor={th.cursorBg}>{under}</Text>
            <Text color={th.text}>{after}</Text>
          </Text>
        );
      })}
    </Box>
  );
}

export interface StatusBarHitZones {
  warn?: [number, number]; // inclusive 1-based terminal columns
  theme?: [number, number];
  help: [number, number];
}

export function computeStatusBarLayout(
  width: number,
  unreadErrors: number,
  themeName: string,
): { showTheme: boolean; showWarn: boolean; helpLabel: string; zones: StatusBarHitZones } {
  const helpLabel = width < 52 ? "? help" : "? /help";
  const showTheme = width >= 54;
  const showWarn = unreadErrors > 0;
  const warnText = showWarn ? `⚠ ${unreadErrors}` : "";
  const sepLen = 5; // "  •  "

  // Right edge sits at column (width - 2) because paddingRight=2 leaves a safety margin.
  let rightCursor = Math.max(1, width - 2);
  const helpStart = Math.max(1, rightCursor - helpLabel.length + 1);
  const zones: StatusBarHitZones = { help: [helpStart, rightCursor] };
  rightCursor = helpStart - 1;

  if (showTheme) {
    rightCursor -= sepLen;
    const tStart = Math.max(1, rightCursor - themeName.length + 1);
    zones.theme = [tStart, rightCursor];
    rightCursor = tStart - 1;
  }
  if (showWarn) {
    rightCursor -= sepLen;
    const wStart = Math.max(1, rightCursor - warnText.length + 1);
    zones.warn = [wStart, rightCursor];
  }
  return { showTheme, showWarn, helpLabel, zones };
}

export function AppStatusBar({
  width,
  focusRegion,
  messageText,
  messageSeverity = "info",
  restingText = "",
  unreadErrors = 0,
  themeName,
}: {
  width: number;
  focusRegion: string;
  messageText?: string | null;
  messageSeverity?: "info" | "error";
  restingText?: string;
  unreadErrors?: number;
  themeName: string;
}): React.ReactElement {
  const th = useTheme();
  const icons = useIcons();
  const layout = computeStatusBarLayout(width, unreadErrors, themeName);
  const rightPlain =
    (layout.showWarn ? `${iconGlyph("warn", icons)}${unreadErrors}  •  ` : "") +
    (layout.showTheme ? `${themeName}  •  ` : "") +
    layout.helpLabel;

  const leftBudget = Math.max(6, width - rightPlain.length - 5);
  const body = messageText || (width >= 64 ? restingText : "");
  const maxBody = Math.max(0, leftBudget - focusRegion.length - 5);
  const clippedBody = body && maxBody > 3 ? truncateText(body, maxBody) : "";
  const bodyColor = messageText
    ? messageSeverity === "error"
      ? th.error
      : th.info
    : th.statusFg;

  return (
    <Box
      width={width}
      height={1}
      flexShrink={0}
      backgroundColor={th.statusBg}
      justifyContent="space-between"
      paddingLeft={1}
      paddingRight={2}
    >
      <Box flexShrink={1}>
        <Text color={th.text} backgroundColor={th.statusBg} bold>
          {truncateText(focusRegion, Math.max(4, leftBudget))}
        </Text>
        {clippedBody ? (
          <Text backgroundColor={th.statusBg}>
            <Text color={th.readOnly} backgroundColor={th.statusBg}>{"  •  "}</Text>
            <Text color={bodyColor} backgroundColor={th.statusBg}>{clippedBody}</Text>
          </Text>
        ) : null}
      </Box>
      <Box flexShrink={0}>
        {layout.showWarn && (
          <Text color={th.error} backgroundColor={th.statusBg} bold>
            {iconGlyph("warn", icons)}
            {unreadErrors}
            <Text color={th.readOnly} backgroundColor={th.statusBg}>{"  •  "}</Text>
          </Text>
        )}
        <Text color={th.statusFg} backgroundColor={th.statusBg}>
          {layout.showTheme ? (
            <>
              {themeName}
              <Text color={th.readOnly} backgroundColor={th.statusBg}>{"  •  "}</Text>
            </>
          ) : null}
          {layout.helpLabel}
        </Text>
      </Box>
    </Box>
  );
}

export interface ConfirmAction {
  id: string;
  label: string;
  variant: ButtonVariant;
  keyChar?: string;
  isConfirm?: boolean;
  isCancel?: boolean;
}

/**
 * MentalDesk ConfirmDialog:
 * - Ctrl+Enter runs the single confirm action.
 * - Esc runs cancel.
 * - Enter does NOTHING (never presses a focused button!).
 * - Left/Right or Tab cycles buttons; Space presses the focused button.
 * - Focus NEVER starts on a danger button.
 */
export function ConfirmDialog({
  title,
  lines,
  actions,
  alertMessage,
  alertSeverity = "error",
  busy = false,
  maxWidth = 80,
  isActive,
  onAction,
}: {
  title: string;
  lines: string[];
  actions: ConfirmAction[];
  alertMessage?: string | null;
  alertSeverity?: "error" | "info";
  busy?: boolean;
  maxWidth?: number;
  isActive: boolean;
  onAction: (actionId: string) => void;
}): React.ReactElement {
  const th = useTheme();
  const dialogWidth = Math.max(34, Math.min(64, maxWidth - 4));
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
      if (!isActive || busy || isMouseSequence(input)) return;
      if (key.escape) {
        if (cancelAction) onAction(cancelAction.id);
        return;
      }
      if (isCtrlEnterKey(input, key)) {
        if (confirmAction) onAction(confirmAction.id);
        return;
      }
      if (key.return) {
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
      width={dialogWidth}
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
      <Box marginTop={1} justifyContent="flex-end" gap={2} flexWrap="wrap">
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
