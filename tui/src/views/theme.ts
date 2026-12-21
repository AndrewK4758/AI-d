import { Text } from "ink";
import React, { useEffect, useState } from "react";

export const palette = {
  accent: "#38BDF8",
  accentSoft: "#0EA5E9",
  violet: "#A78BFA",
  emerald: "#34D399",
  amber: "#FBBF24",
  rose: "#F87171",
  text: "#E2E8F0",
  subtext: "#94A3B8",
  muted: "#64748B",
  border: "#334155",
  pillBg: "#1E293B",
  activeBg: "#0C4A6E",
} as const;

export function formatCtx(n?: number): string {
  if (!n || n <= 0) return "";
  if (n >= 1024) {
    const k = Math.round(n / 1024);
    return `${k}K`;
  }
  return String(n);
}

export function padCol(s: string, w: number): string {
  if (s.length >= w) {
    return w > 1 ? `${s.slice(0, w - 1)}…` : s.slice(0, w);
  }
  return s + " ".repeat(w - s.length);
}

export function truncateText(s: string, max: number): string {
  if (max <= 0) return "";
  const single = s.replace(/\s+/g, " ").trim();
  if (single.length <= max) return single;
  return max > 1 ? `${single.slice(0, max - 1)}…` : single.slice(0, max);
}

export function progressBar(passed: number, total: number, width = 8): string {
  if (total <= 0) return "░".repeat(width);
  const ratio = Math.max(0, Math.min(1, passed / total));
  const filled = Math.round(ratio * width);
  return "█".repeat(filled) + "░".repeat(width - filled);
}

export function Divider({ width }: { width: number }): React.ReactElement {
  const len = Math.max(8, width);
  return React.createElement(Text, { color: palette.border }, "─".repeat(len));
}

export function Badge({
  label,
  color = palette.text,
  bg = palette.pillBg,
  bold = false,
}: {
  label: string;
  color?: string;
  bg?: string;
  bold?: boolean;
}): React.ReactElement {
  return React.createElement(
    Text,
    { color, backgroundColor: bg, bold },
    ` ${label} `,
  );
}

const SPINNER_FRAMES = ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"];

export function Spinner({ label }: { label: string }): React.ReactElement {
  const [frame, setFrame] = useState(0);
  const [startedAt] = useState(() => Date.now());
  const [elapsedSec, setElapsedSec] = useState(0);

  useEffect(() => {
    const timer = setInterval(() => {
      setFrame((f) => (f + 1) % SPINNER_FRAMES.length);
      setElapsedSec((Date.now() - startedAt) / 1000);
    }, 80);
    return () => clearInterval(timer);
  }, [startedAt]);

  const glyph = SPINNER_FRAMES[frame] ?? "⠋";
  return React.createElement(
    Text,
    { color: palette.accent },
    `${glyph} ${label} `,
    React.createElement(Text, { color: palette.muted }, `(${elapsedSec.toFixed(1)}s)`),
  );
}
