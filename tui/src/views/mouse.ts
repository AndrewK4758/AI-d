import { useStdin, useStdout } from "ink";
import { useEffect, useRef } from "react";

export interface MouseEvent {
  kind: "press" | "drag" | "release" | "wheel_up" | "wheel_down";
  button: "left" | "middle" | "right" | "none";
  col: number; // 1-based terminal column
  row: number; // 1-based terminal row
  shift: boolean;
  alt: boolean;
  ctrl: boolean;
}

export interface TaggedMouseEvent {
  seq: number;
  event: MouseEvent;
  batch?: Array<{ seq: number; event: MouseEvent }>;
}

/**
 * Drains unseen mouse events in chronological order so React state batching never
 * drops press, drag, or release events arriving in the same stdin chunk.
 */
export function drainMouseEvents(
  tagged: TaggedMouseEvent | null,
  lastSeqRef: { current: number },
): MouseEvent[] {
  if (!tagged || tagged.seq <= lastSeqRef.current) return [];
  const items = tagged.batch?.length ? tagged.batch : [{ seq: tagged.seq, event: tagged.event }];
  const out: MouseEvent[] = [];
  for (const item of items) {
    if (item.seq > lastSeqRef.current) {
      out.push(item.event);
    }
  }
  lastSeqRef.current = tagged.seq;
  return out;
}

const WHOLE_MOUSE_RE = /^(?:\x1b?\[<\d+;\d+;\d+[Mm])+$/;
const ANY_MOUSE_RE = /\x1b?\[<\d+;\d+;\d+[Mm]/g;
const PARSE_MOUSE_RE = /\x1b?\[<(\d+);(\d+);(\d+)([Mm])/g;

/**
 * Returns true if the entire input string consists of SGR 1006 mouse sequences.
 */
export function isMouseSequence(input: string): boolean {
  return input.length > 0 && WHOLE_MOUSE_RE.test(input);
}

/**
 * Strips any embedded SGR 1006 mouse escape sequences so they never leak into text inputs.
 */
export function stripMouseSequences(input: string): string {
  return input.replace(ANY_MOUSE_RE, "");
}

/**
 * Parses SGR 1006 mouse events (\x1b[<btn;col;rowM|m) from a raw stdin chunk.
 */
export function parseMouseEvents(chunk: string): MouseEvent[] {
  const out: MouseEvent[] = [];
  PARSE_MOUSE_RE.lastIndex = 0;
  let m: RegExpExecArray | null;
  while ((m = PARSE_MOUSE_RE.exec(chunk)) !== null) {
    const rawBtn = Number.parseInt(m[1]!, 10);
    const col = Number.parseInt(m[2]!, 10);
    const row = Number.parseInt(m[3]!, 10);
    const isRelease = m[4] === "m";
    const shift = (rawBtn & 4) !== 0;
    const alt = (rawBtn & 8) !== 0;
    const ctrl = (rawBtn & 16) !== 0;

    if ((rawBtn & 64) !== 0) {
      const wheelDir = rawBtn & 3;
      if (wheelDir !== 0 && wheelDir !== 1) continue;
      out.push({
        kind: wheelDir === 0 ? "wheel_up" : "wheel_down",
        button: "none",
        col,
        row,
        shift,
        alt,
        ctrl,
      });
      continue;
    }

    const code = rawBtn & 3;
    const button: MouseEvent["button"] =
      code === 0 ? "left" : code === 1 ? "middle" : code === 2 ? "right" : "none";
    const kind: MouseEvent["kind"] = isRelease
      ? "release"
      : (rawBtn & 32) !== 0
        ? "drag"
        : "press";
    out.push({
      kind,
      button,
      col,
      row,
      shift,
      alt,
      ctrl,
    });
  }
  return out;
}

/**
 * Enables SGR 1006 mouse button, drag (1002), and wheel tracking (no hover 1003 spam;
 * users hold Shift in Ghostty for native text selection) strictly on interactive TTYs,
 * and parses incoming SGR events from stdin (including synthetic events in tests).
 */
export function useMouseTracking({
  enabled,
  onEvent,
}: {
  enabled: boolean;
  onEvent: (ev: MouseEvent) => void;
}): void {
  const { stdin } = useStdin();
  const { stdout } = useStdout();
  const handlerRef = useRef(onEvent);
  handlerRef.current = onEvent;

  useEffect(() => {
    if (!enabled) return;
    const tty = stdout as { isTTY?: boolean; write?: (s: string) => unknown } | undefined;
    const shouldEmitEscapes = Boolean(tty?.isTTY && typeof tty?.write === "function");
    if (shouldEmitEscapes) {
      tty!.write!("\x1b[?1000h\x1b[?1002h\x1b[?1006h");
    }

    const onData = (chunk: Buffer | string) => {
      const text = typeof chunk === "string" ? chunk : chunk.toString("utf8");
      if (!text.includes("[<")) return;
      for (const ev of parseMouseEvents(text)) {
        handlerRef.current(ev);
      }
    };
    const inStream = stdin as {
      on?: (ev: string, fn: (c: Buffer | string) => void) => void;
      off?: (ev: string, fn: (c: Buffer | string) => void) => void;
    } | undefined;
    if (typeof inStream?.on === "function") {
      inStream.on("data", onData);
    }

    return () => {
      if (typeof inStream?.off === "function") {
        inStream.off("data", onData);
      }
      if (shouldEmitEscapes) {
        try {
          tty!.write!("\x1b[?1006l\x1b[?1002l\x1b[?1000l");
        } catch {
          // Ignore teardown write error during exit.
        }
      }
    };
  }, [enabled, stdin, stdout]);
}
