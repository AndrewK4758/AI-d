import { useStdin, type Key } from "ink";
import { useEffect, useRef } from "react";

const F1_SEQUENCE_RE = /^\x1b(?:OP|\[\[A|\[(?:1(?:;1(?::[12])?)?)?P|\[11(?:;1(?::[12])?)?~)$/;
const LEGACY_CTRL_ENTER = "\x1b[27;5;13~";

/**
 * Matches press/repeat F1 escape sequences across Kitty keyboard protocol and legacy
 * terminals (ignoring :3 release events).
 */
export function isF1Sequence(seq: string): boolean {
  return F1_SEQUENCE_RE.test(seq);
}

export interface RawSpecialKeyHandlers {
  isActive?: boolean;
  onF1?: () => void;
  onCtrlEnter?: () => void;
}

interface InkEventEmitter {
  on?: (ev: string, fn: (data: string) => void) => void;
  off?: (ev: string, fn: (data: string) => void) => void;
  removeListener?: (ev: string, fn: (data: string) => void) => void;
}

/**
 * Listens for F1 (via Ink 8's internal input emitter so readable/data mode never races)
 * and xterm modifyOtherKeys Ctrl+Enter (\x1b[27;5;13~, which Ink drops before useInput).
 * Kitty Ctrl+Enter (\x1b[13;5u) is handled cleanly via isCtrlEnterKey in useInput.
 */
export function useRawSpecialKeys({
  isActive = true,
  onF1,
  onCtrlEnter,
}: RawSpecialKeyHandlers): void {
  const ctx = useStdin() as unknown as {
    stdin?: NodeJS.ReadStream;
    internal_eventEmitter?: InkEventEmitter;
  };
  const stdin = ctx.stdin;
  const emitter = ctx.internal_eventEmitter;
  const f1Ref = useRef(onF1);
  const ctrlEnterRef = useRef(onCtrlEnter);
  f1Ref.current = onF1;
  ctrlEnterRef.current = onCtrlEnter;

  // Prefer Ink's internal_eventEmitter for F1 so we never race Ink's stdin.read() loop.
  useEffect(() => {
    if (!isActive || !onF1) return;
    if (emitter && typeof emitter.on === "function") {
      const onInput = (data: string) => {
        if (isF1Sequence(data)) {
          f1Ref.current?.();
        }
      };
      emitter.on("input", onInput);
      return () => {
        if (typeof emitter.off === "function") emitter.off("input", onInput);
        else emitter.removeListener?.("input", onInput);
      };
    }
    if (!stdin || typeof stdin.on !== "function") return;
    const onData = (chunk: Buffer | string) => {
      const seq = typeof chunk === "string" ? chunk : chunk.toString("utf8");
      if (isF1Sequence(seq)) {
        f1Ref.current?.();
      }
    };
    stdin.on("data", onData);
    return () => {
      stdin.off("data", onData);
    };
  }, [isActive, Boolean(onF1), emitter, stdin]);

  // Listen directly on stdin ONLY for xterm modifyOtherKeys Ctrl+Enter (\x1b[27;5;13~).
  useEffect(() => {
    if (!isActive || !onCtrlEnter || !stdin || typeof stdin.on !== "function") return;
    const onData = (chunk: Buffer | string) => {
      const seq = typeof chunk === "string" ? chunk : chunk.toString("utf8");
      if (seq === LEGACY_CTRL_ENTER) {
        ctrlEnterRef.current?.();
      }
    };
    stdin.on("data", onData);
    return () => {
      stdin.off("data", onData);
    };
  }, [isActive, Boolean(onCtrlEnter), stdin]);
}

/**
 * Matches Kitty keyboard Ctrl+Enter (key.ctrl && key.return).
 * Note: Ctrl+J inserts a newline per Antigravity CLI defaults and is NOT Ctrl+Enter.
 */
export function isCtrlEnterKey(_input: string, key: Key): boolean {
  return Boolean(key.ctrl && key.return);
}

/**
 * Antigravity CLI default newline bindings in the prompt box: Shift+Enter or Ctrl+J.
 */
export function isNewlineKey(input: string, key: Key): boolean {
  return Boolean((key.return && key.shift) || (key.ctrl && input === "j"));
}

export function isAltBracketLeft(input: string, key: Key): boolean {
  return Boolean(key.meta && input === "[");
}

export function isAltBracketRight(input: string, key: Key): boolean {
  return Boolean(key.meta && input === "]");
}
