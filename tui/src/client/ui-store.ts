import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import type { GraphicsMode } from "../views/kittyGraphics.js";
import type { IconStyle, ThemeId } from "../views/theme.js";

export type SavedRoutePage = "home" | "agent" | "proxy" | "eval";

export interface SavedUIState {
  version: 2;
  theme: ThemeId;
  iconStyle: IconStyle;
  graphicsMode?: GraphicsMode;
  lastRoute: SavedRoutePage;
  lastSessionId?: string;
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
  const clean: SavedUIState = {
    version: 2,
    theme: state.theme,
    iconStyle: state.iconStyle,
    ...(state.graphicsMode ? { graphicsMode: state.graphicsMode } : {}),
    lastRoute: state.lastRoute,
    ...(state.lastSessionId ? { lastSessionId: state.lastSessionId } : {}),
  };
  fs.writeFileSync(tmp, JSON.stringify(clean, null, 2), { encoding: "utf8", mode: 0o600 });
  fs.renameSync(tmp, filePath);
}
