import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import type { GraphicsMode } from "../views/kittyGraphics.js";
import type { IconStyle, ThemeId } from "../views/theme.js";

export type SavedRoutePage = "home" | "agent" | "proxy" | "eval";
export type TranscriptViewMode = "compact" | "expanded";

export interface ModelSamplingPrefs {
  autoCompact: boolean;
  compactThreshold: number;
  temperature?: number;
  topP?: number;
  topK?: number;
  minP?: number;
  repeatPenalty?: number;
  presencePenalty?: number;
  frequencyPenalty?: number;
  maxTokens?: number;
  seed?: number;
}

export const DEFAULT_SAMPLING_PREFS: ModelSamplingPrefs = {
  autoCompact: true,
  compactThreshold: 0.75,
};

export interface SavedUIState {
  version: 2;
  theme: ThemeId;
  iconStyle: IconStyle;
  graphicsMode?: GraphicsMode;
  transcriptMode?: TranscriptViewMode;
  sampling?: ModelSamplingPrefs;
  lastRoute: SavedRoutePage;
  lastSessionId?: string;
}

export function sanitizeSamplingPrefs(raw: unknown): ModelSamplingPrefs {
  if (!raw || typeof raw !== "object") {
    return { ...DEFAULT_SAMPLING_PREFS };
  }
  const obj = raw as Record<string, unknown>;
  const autoCompact = typeof obj.autoCompact === "boolean" ? obj.autoCompact : true;
  const rawThreshold =
    typeof obj.compactThreshold === "number" && Number.isFinite(obj.compactThreshold)
      ? obj.compactThreshold
      : DEFAULT_SAMPLING_PREFS.compactThreshold;
  const compactThreshold = Number(Math.max(0.3, Math.min(0.95, rawThreshold)).toFixed(2));
  const out: ModelSamplingPrefs = { autoCompact, compactThreshold };

  const numIn = (key: string, min: number, max: number, inclusiveMin = true): number | undefined => {
    const v = obj[key];
    if (typeof v !== "number" || !Number.isFinite(v)) return undefined;
    if (inclusiveMin ? v < min : v <= min) return undefined;
    if (v > max) return undefined;
    return Number(v.toFixed(4));
  };
  const intIn = (key: string, min: number, max?: number): number | undefined => {
    const v = obj[key];
    if (typeof v !== "number" || !Number.isFinite(v)) return undefined;
    const rounded = Math.round(v);
    if (rounded < min) return undefined;
    if (max !== undefined && rounded > max) return undefined;
    return rounded;
  };

  const temperature = numIn("temperature", 0, 2);
  if (temperature !== undefined) out.temperature = temperature;
  const topP = numIn("topP", 0, 1, false);
  if (topP !== undefined) out.topP = topP;
  const topK = intIn("topK", 0);
  if (topK !== undefined) out.topK = topK;
  const minP = numIn("minP", 0, 1);
  if (minP !== undefined) out.minP = minP;
  const repeatPenalty = numIn("repeatPenalty", 0, 5, false);
  if (repeatPenalty !== undefined) out.repeatPenalty = repeatPenalty;
  const presencePenalty = numIn("presencePenalty", -2, 2);
  if (presencePenalty !== undefined) out.presencePenalty = presencePenalty;
  const frequencyPenalty = numIn("frequencyPenalty", -2, 2);
  if (frequencyPenalty !== undefined) out.frequencyPenalty = frequencyPenalty;
  const maxTokens = intIn("maxTokens", 1);
  if (maxTokens !== undefined) out.maxTokens = maxTokens;
  const seed = intIn("seed", -2147483648, 2147483647);
  if (seed !== undefined) out.seed = seed;

  return out;
}

export function defaultUIStatePath(): string {
  if (process.env.AID_UI_STATE_PATH) {
    return process.env.AID_UI_STATE_PATH;
  }
  const dataHome = process.env.XDG_DATA_HOME || path.join(os.homedir(), ".local", "share");
  return path.join(dataHome, "aid", "ui-state.json");
}

export function loadUIState(filePath = defaultUIStatePath()): SavedUIState | null {
  try {
    if (!fs.existsSync(filePath)) return null;
    const raw = fs.readFileSync(filePath, "utf8");
    const parsed = JSON.parse(raw) as Partial<SavedUIState>;
    if (parsed.version !== 2) return null;
    const theme: ThemeId = parsed.theme === "ollie" ? "ollie" : "solar-forge";
    const iconStyle: IconStyle = parsed.iconStyle === "nerd" ? "nerd" : "plain";
    const graphicsMode: GraphicsMode =
      parsed.graphicsMode === "on" || parsed.graphicsMode === "off" ? parsed.graphicsMode : "auto";
    const transcriptMode: TranscriptViewMode =
      parsed.transcriptMode === "expanded" ? "expanded" : "compact";
    const sampling = parsed.sampling ? sanitizeSamplingPrefs(parsed.sampling) : undefined;
    const validRoutes = new Set<SavedRoutePage>(["home", "agent", "proxy", "eval"]);
    const lastRoute: SavedRoutePage =
      parsed.lastRoute && validRoutes.has(parsed.lastRoute) ? parsed.lastRoute : "home";
    const lastSessionId =
      typeof parsed.lastSessionId === "string" && parsed.lastSessionId.trim().length > 0
        ? parsed.lastSessionId.trim()
        : undefined;
    return {
      version: 2,
      theme,
      iconStyle,
      graphicsMode,
      transcriptMode,
      ...(sampling ? { sampling } : {}),
      lastRoute,
      lastSessionId,
    };
  } catch {
    return null;
  }
}

export function saveUIState(state: SavedUIState, filePath = defaultUIStatePath()): void {
  const dir = path.dirname(filePath);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmp = `${filePath}.${process.pid}.${Date.now()}.tmp`;
  const cleanSampling = state.sampling ? sanitizeSamplingPrefs(state.sampling) : undefined;
  const clean: SavedUIState = {
    version: 2,
    theme: state.theme,
    iconStyle: state.iconStyle,
    ...(state.graphicsMode ? { graphicsMode: state.graphicsMode } : {}),
    ...(state.transcriptMode ? { transcriptMode: state.transcriptMode } : {}),
    ...(cleanSampling ? { sampling: cleanSampling } : {}),
    lastRoute: state.lastRoute,
    ...(state.lastSessionId ? { lastSessionId: state.lastSessionId } : {}),
  };
  fs.writeFileSync(tmp, JSON.stringify(clean, null, 2), { encoding: "utf8", mode: 0o600 });
  fs.renameSync(tmp, filePath);
}
