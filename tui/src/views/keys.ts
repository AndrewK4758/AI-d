import { useStdin, type Key } from "ink";
import { useEffect, useRef } from "react";

const F1_SEQUENCES = new Set(["\x1bOP", "\x1b[11~", "\x1b[P", "\x1b[1;1P", "\x1b[[A"]);
const LEGACY_CTRL_ENTER = "\x1b[27;5;13~";

export interface RawSpecialKeyHandlers {
  isActive?: boolean;
  onF1?: () => void;
  onCtrlEnter?: () => void;
}

/**
 * Listens directly on stdin for terminal sequences that Ink's useInput key object
 * does not expose as named booleans (F1 and xterm modifyOtherKeys Ctrl+Enter).
 * Kitty Ctrl+Enter (\x1b[13;5u) is handled cleanly via isCtrlEnterKey in useInput
 * so events never double-fire.
 */
export function useRawSpecialKeys({
  isActive = true,
  onF1,
  onCtrlEnter,
}: RawSpecialKeyHandlers): void {
  const { stdin } = useStdin();
  const f1Ref = useRef(onF1);
  const ctrlEnterRef = useRef(onCtrlEnter);
  f1Ref.current = onF1;
  ctrlEnterRef.current = onCtrlEnter;

  useEffect(() => {
    if (!isActive || !stdin || typeof stdin.on !== "function") return;
    const onData = (chunk: Buffer | string) => {
      const seq = typeof chunk === "string" ? chunk : chunk.toString("utf8");
      if (F1_SEQUENCES.has(seq)) {
        f1Ref.current?.();
      } else if (seq === LEGACY_CTRL_ENTER) {
        ctrlEnterRef.current?.();
      }
    };
    stdin.on("data", onData);
    return () => {
      stdin.off("data", onData);
    };
  }, [isActive, stdin]);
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
