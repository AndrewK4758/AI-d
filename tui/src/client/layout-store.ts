import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import type { WorkspaceLayout } from "../views/layoutTree.js";
import type { ThemeId } from "../views/theme.js";

export interface SavedWorkspaceState {
  version: 1;
  theme: ThemeId;
  layout: WorkspaceLayout;
}

export function defaultLayoutPath(): string {
  if (process.env.AID_LAYOUT_PATH) {
    return process.env.AID_LAYOUT_PATH;
  }
  const dataHome = process.env.XDG_DATA_HOME || path.join(os.homedir(), ".local", "share");
  return path.join(dataHome, "aid", "layout.json");
}

export function loadWorkspaceLayout(filePath = defaultLayoutPath()): SavedWorkspaceState | null {
  try {
    if (!fs.existsSync(filePath)) return null;
    const raw = fs.readFileSync(filePath, "utf8");
    const parsed = JSON.parse(raw) as Partial<SavedWorkspaceState>;
    if (
      parsed.version !== 1 ||
      !parsed.layout ||
      !Array.isArray(parsed.layout.tabs) ||
      parsed.layout.tabs.length === 0 ||
      typeof parsed.layout.activeTabId !== "string"
    ) {
      return null;
    }
    const theme: ThemeId = parsed.theme === "ollie" ? "ollie" : "solar-forge";
    return {
      version: 1,
      theme,
      layout: parsed.layout,
    };
  } catch {
    return null;
  }
}

export function saveWorkspaceLayout(
  state: SavedWorkspaceState,
  filePath = defaultLayoutPath(),
): void {
  const dir = path.dirname(filePath);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmp = `${filePath}.${process.pid}.${Date.now()}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(state, null, 2), { encoding: "utf8", mode: 0o600 });
  fs.renameSync(tmp, filePath);
}
