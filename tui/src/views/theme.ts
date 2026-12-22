import { Text } from "ink";
import React, { createContext, useContext } from "react";

export type ThemeId = "solar-forge" | "ollie";
export type IconStyle = "plain" | "nerd";

export interface ThemePalette {
  id: ThemeId;
  name: string;
  gold: string;
  amber: string;
  vermilion: string;
  rose: string;
  emerald: string;
  teal: string;
  accent: string;
  accentSoft: string;
  violet: string;
  text: string;
  subtext: string;
  muted: string;
  border: string;
  pillBg: string;
  activeBg: string;
  // MentalDesk shared UI schemes
  statusBg: string;
  statusFg: string;
  buttonPrimaryBg: string;
  buttonPrimaryFg: string;
  buttonDangerBg: string;
  buttonDangerFg: string;
  buttonSecondaryBg: string;
  buttonSecondaryFg: string;
  buttonFocusBg: string;
  buttonFocusFg: string;
  cursorBg: string;
  cursorFg: string;
  error: string;
  warning: string;
  success: string;
  info: string;
  readOnly: string;
}

export interface AppSchemes {
  diffAdded: string;
  diffRemoved: string;
  diffHunk: string;
  kvHit: string;
  kvPartial: string;
}

export const SOLAR_FORGE_THEME: ThemePalette = {
  id: "solar-forge",
  name: "Solar Forge",
  gold: "#FFD300",
  amber: "#FF9800",
  vermilion: "#FF3D00",
  rose: "#FF5370",
  emerald: "#98C379",
  teal: "#80CBC4",
  accent: "#89DDF7",
  accentSoft: "#7AA2F7",
  violet: "#D46B66",
  text: "#E8E2D5",
  subtext: "#CFC6B8",
  muted: "#9EA3B0",
  border: "#383530",
  pillBg: "#292731",
  activeBg: "#332D22",
  statusBg: "#1F1D1A",
  statusFg: "#CFC6B8",
  buttonPrimaryBg: "#FFD300",
  buttonPrimaryFg: "#1A1815",
  buttonDangerBg: "#B9333C",
  buttonDangerFg: "#F5F2EC",
  buttonSecondaryBg: "#2E2C33",
  buttonSecondaryFg: "#E8E2D5",
  buttonFocusBg: "#89DDF7",
  buttonFocusFg: "#15181C",
  cursorBg: "#FFD300",
  cursorFg: "#1A1815",
  error: "#FF5370",
  warning: "#FF9800",
  success: "#98C379",
  info: "#89DDF7",
  readOnly: "#9EA3B0",
};

export const OLLIE_THEME: ThemePalette = {
  id: "ollie",
  name: "Ollie",
  gold: "#FFC21D",
  amber: "#FF5E1E",
  vermilion: "#FF3D48",
  rose: "#FF3D48",
  emerald: "#3BFF99",
  teal: "#1FA6AC",
  accent: "#1FFAFF",
  accentSoft: "#4488FF",
  violet: "#B08528",
  text: "#B8BCD6",
  subtext: "#8A8EAC",
  muted: "#6F7492",
  border: "#3A3942",
  pillBg: "#2A292D",
  activeBg: "#1E3A66",
  statusBg: "#1A1922",
  statusFg: "#8A8DAE",
  buttonPrimaryBg: "#FFC21D",
  buttonPrimaryFg: "#16151C",
  buttonDangerBg: "#C72D3B",
  buttonDangerFg: "#F4F5FA",
  buttonSecondaryBg: "#2E2D38",
  buttonSecondaryFg: "#C4C8E0",
  buttonFocusBg: "#1FFAFF",
  buttonFocusFg: "#10161E",
  cursorBg: "#1FFAFF",
  cursorFg: "#10161E",
  error: "#FF3D48",
  warning: "#FF5E1E",
  success: "#3BFF99",
  info: "#1FFAFF",
  readOnly: "#6F7492",
};

export function getTheme(id: ThemeId): ThemePalette {
  return id === "ollie" ? OLLIE_THEME : SOLAR_FORGE_THEME;
}

export function deriveAppSchemes(theme: ThemePalette): AppSchemes {
  return {
    diffAdded: theme.success,
    diffRemoved: theme.error,
    diffHunk: theme.info,
    kvHit: theme.success,
    kvPartial: theme.warning,
  };
}

export const ThemeContext = createContext<ThemePalette>(SOLAR_FORGE_THEME);
export const IconContext = createContext<IconStyle>("plain");

export function useTheme(): ThemePalette {
  return useContext(ThemeContext);
}

export function useIcons(): IconStyle {
  return useContext(IconContext);
}

export type IconKind =
  | "running"
  | "approval"
  | "queued"
  | "failed"
  | "idle"
  | "done"
  | "pending"
  | "skipped"
  | "selected"
  | "blank"
  | "brand"
  | "warn"
  | "shield";

const PLAIN_ICONS: Record<IconKind, string> = {
  running: "▸ ",
  approval: "⚠ ",
  queued: "◷ ",
  failed: "✗ ",
  idle: "· ",
  done: "✓ ",
  pending: "○ ",
  skipped: "– ",
  selected: "▸ ",
  blank: "  ",
  brand: "◆ ",
  warn: "⚠ ",
  shield: "◈ ",
};

const NERD_ICONS: Record<IconKind, string> = {
  running: "\uf04b ", // nf-fa-play
  approval: "\uf071 ", // nf-fa-warning
  queued: "\uf017 ", // nf-fa-clock_o
  failed: "\uf00d ", // nf-fa-times
  idle: "\uf10c ", // nf-fa-circle_o
  done: "\uf00c ", // nf-fa-check
  pending: "\uf10c ", // nf-fa-circle_o
  skipped: "\uf068 ", // nf-fa-minus
  selected: "\uf0da ", // nf-fa-caret_right
  blank: "  ",
  brand: "\uf219 ", // nf-fa-diamond
  warn: "\uf071 ", // nf-fa-warning
  shield: "\uf132 ", // nf-fa-shield
};

/**
 * Returns a fixed 2-cell glyph field (symbol + single space) so columns stay aligned
 * across Plain Unicode and Nerd Font styles. Zero emoji are used.
 */
export function iconGlyph(kind: IconKind, style: IconStyle = "plain"): string {
  return style === "nerd" ? NERD_ICONS[kind] : PLAIN_ICONS[kind];
}

export function formatCtx(n?: number): string {
  if (!n || n <= 0) return "";
  if (n >= 1024) {
    return `${Math.round(n / 1024)}K`;
  }
  return String(n);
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
  const th = useTheme();
  const len = Math.max(8, width);
  return React.createElement(Text, { color: th.border }, "─".repeat(len));
}

export function Badge({
  label,
  color,
  bg,
  bold = false,
}: {
  label: string;
  color?: string;
  bg?: string;
  bold?: boolean;
}): React.ReactElement {
  const th = useTheme();
  return React.createElement(
    Text,
    { color: color ?? th.text, backgroundColor: bg ?? th.pillBg, bold },
    ` ${label} `,
  );
}
