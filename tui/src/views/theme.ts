import { Text } from "ink";
import React, { createContext, useContext, useEffect, useState } from "react";

export type ThemeId = "solar-forge" | "ollie";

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
  text: "#8A8DAE",
  subtext: "#8A8EAC",
  muted: "#684432",
  border: "#3A3942",
  pillBg: "#2A292D",
  activeBg: "#1E3A66",
};

export function getTheme(id: ThemeId): ThemePalette {
  return id === "ollie" ? OLLIE_THEME : SOLAR_FORGE_THEME;
}

export const palette: ThemePalette = SOLAR_FORGE_THEME;

export const ThemeContext = createContext<ThemePalette>(SOLAR_FORGE_THEME);

export function useTheme(): ThemePalette {
  return useContext(ThemeContext);
}

export function formatCtx(n?: number): string {
  if (!n || n <= 0) return "";
  if (n >= 1024) {
    return `${Math.round(n / 1024)}K`;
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

const SPINNER_FRAMES = ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"];

export function Spinner({ label }: { label: string }): React.ReactElement {
  const th = useTheme();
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
    { color: th.gold },
    `${glyph} ${label} `,
    React.createElement(Text, { color: th.muted }, `(${elapsedSec.toFixed(1)}s)`),
  );
}
