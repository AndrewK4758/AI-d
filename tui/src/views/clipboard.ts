import { execFile, spawn } from "node:child_process";
import { stripMouseSequences } from "./mouse.js";
import { parseMarkdownBlocks } from "./textFormat.js";

const OSC52_MAX_BYTES = 74994;

/**
 * Strips leaked SGR mouse bytes and normalizes line endings on pasted text.
 * When singleLine is true (e.g. search/rename inputs), collapses whitespace to single spaces.
 */
export function normalizePastedText(raw: string, singleLine = false): string {
  const clean = stripMouseSequences(raw).replace(/\r\n/g, "\n").replace(/\r/g, "\n");
  if (singleLine) {
    return clean.replace(/\s+/g, " ").trim();
  }
  return clean;
}

/**
 * Extracts the contents of the last fenced code block from Markdown text, or null if none.
 */
export function extractLastCodeBlock(markdown: string): string | null {
  const blocks = parseMarkdownBlocks(markdown);
  for (let i = blocks.length - 1; i >= 0; i--) {
    const b = blocks[i]!;
    if (b.kind === "code") {
      return b.lines.join("\n");
    }
  }
  return null;
}

/**
 * Formats conversation turns into clean Markdown for clipboard export, skipping tool noise.
 */
export function formatTranscriptForCopy(
  turns: Array<{ role: string; text: string }>,
  activeText = "",
): string {
  const parts: string[] = [];
  for (const t of turns) {
    if (t.role === "tool") continue;
    const text = t.text.trim();
    if (!text) continue;
    if (t.role === "user") {
      const quoted = text
        .split("\n")
        .map((ln) => `> ${ln}`)
        .join("\n");
      parts.push(`> User\n${quoted}`);
    } else if (t.role === "assistant") {
      parts.push(`AI-d\n${text}`);
    }
  }
  if (activeText.trim()) {
    parts.push(`AI-d\n${activeText.trim()}`);
  }
  return parts.join("\n\n");
}

/**
 * Builds a base64-encoded OSC 52 escape sequence for terminal clipboard writes.
 * Truncates raw UTF-8 bytes safely to the 74994-byte OSC 52 payload limit.
 */
export function buildOsc52Sequence(text: string): string {
  let buf = Buffer.from(text, "utf8");
  if (buf.length > OSC52_MAX_BYTES) {
    buf = buf.subarray(0, OSC52_MAX_BYTES);
    // Avoid splitting a multi-byte UTF-8 sequence at the tail.
    while (buf.length > 0 && (buf[buf.length - 1]! & 0xc0) === 0x80) {
      buf = buf.subarray(0, buf.length - 1);
    }
  }
  return `\x1b]52;c;${buf.toString("base64")}\x07`;
}

function trySpawnCopy(cmd: string, args: string[], text: string): Promise<boolean> {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (ok: boolean) => {
      if (settled) return;
      settled = true;
      resolve(ok);
    };
    let child: ReturnType<typeof spawn>;
    try {
      child = spawn(cmd, args, { stdio: ["pipe", "ignore", "ignore"] });
    } catch {
      finish(false);
      return;
    }
    const timer = setTimeout(() => {
      try {
        child.kill();
      } catch {
        // Ignore timeout kill errors.
      }
      finish(false);
    }, 1500);
    child.on("error", () => {
      clearTimeout(timer);
      finish(false);
    });
    child.on("close", (code) => {
      clearTimeout(timer);
      finish(code === 0);
    });
    try {
      child.stdin?.end(text, "utf8");
    } catch {
      clearTimeout(timer);
      finish(false);
    }
  });
}

function tryExecPaste(cmd: string, args: string[]): Promise<string | null> {
  return new Promise((resolve) => {
    try {
      execFile(cmd, args, { timeout: 1200, maxBuffer: 1024 * 1024, encoding: "utf8" }, (err, out) => {
        if (err) {
          resolve(null);
          return;
        }
        resolve(typeof out === "string" ? out : null);
      });
    } catch {
      resolve(null);
    }
  });
}

/**
 * Copies text via OSC 52 (when stdout is a TTY) and native clipboard helpers (wl-copy/xclip/pbcopy).
 * Never throws.
 */
export async function writeClipboard(
  text: string,
  stdout?: NodeJS.WritableStream,
): Promise<{ ok: boolean; method: string }> {
  let oscOk = false;
  const tty = stdout as { isTTY?: boolean; write?: (s: string) => unknown } | undefined;
  if (tty?.isTTY && typeof tty.write === "function") {
    try {
      tty.write(buildOsc52Sequence(text));
      oscOk = true;
    } catch {
      oscOk = false;
    }
  }

  let nativeMethod = "";
  if (process.platform === "darwin") {
    if (await trySpawnCopy("pbcopy", [], text)) nativeMethod = "pbcopy";
  } else if (process.env.WAYLAND_DISPLAY) {
    if (await trySpawnCopy("wl-copy", [], text)) nativeMethod = "wl-copy";
  } else if (process.env.DISPLAY) {
    if (await trySpawnCopy("xclip", ["-selection", "clipboard"], text)) nativeMethod = "xclip";
  }

  if (nativeMethod && oscOk) return { ok: true, method: `${nativeMethod}+osc52` };
  if (nativeMethod) return { ok: true, method: nativeMethod };
  if (oscOk) return { ok: true, method: "osc52" };
  return { ok: false, method: "none" };
}

/**
 * Reads clipboard text via native helpers (wl-paste/xclip/xsel/pbpaste). Never throws.
 */
export async function readClipboard(): Promise<string | null> {
  if (process.platform === "darwin") {
    return tryExecPaste("pbpaste", []);
  }
  if (process.env.WAYLAND_DISPLAY) {
    const wl = await tryExecPaste("wl-paste", ["--no-newline"]);
    if (wl !== null) return wl;
  }
  if (process.env.DISPLAY) {
    const xc = await tryExecPaste("xclip", ["-o", "-selection", "clipboard"]);
    if (xc !== null) return xc;
    const xs = await tryExecPaste("xsel", ["-ob"]);
    if (xs !== null) return xs;
  }
  return null;
}
