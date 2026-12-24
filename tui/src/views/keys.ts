import { useStdin, type Key } from "ink";
import { useEffect, useRef } from "react";

const LEGACY_CTRL_ENTER = "\x1b[27;5;13~";

export interface RawSpecialKeyHandlers {
  isActive?: boolean;
  onCtrlEnter?: () => void;
}

interface InkEventEmitter {
  on?: (ev: string, fn: (data: string) => void) => void;
  off?: (ev: string, fn: (data: string) => void) => void;
  removeListener?: (ev: string, fn: (data: string) => void) => void;
}

/**
 * Listens directly on stdin strictly for xterm modifyOtherKeys Ctrl+Enter
 * (\x1b[27;5;13~), which Ink drops before useInput.
 * Kitty Ctrl+Enter (\x1b[13;5u) is handled cleanly via isCtrlEnterKey in useInput.
 */
export function useRawSpecialKeys({
  isActive = true,
  onCtrlEnter,
}: RawSpecialKeyHandlers): void {
  const { stdin } = useStdin();
  const ctrlEnterRef = useRef(onCtrlEnter);
  ctrlEnterRef.current = onCtrlEnter;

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
 * Subscribes to Ink 8's bracketed-paste channel so multi-line pastes insert
 * atomically without firing individual Enter/submit events.
 */
export function usePasteListener(isActive: boolean, onPaste: (text: string) => void): void {
  const ctx = useStdin() as unknown as {
    internal_eventEmitter?: InkEventEmitter;
  };
  const emitter = ctx.internal_eventEmitter;
  const handlerRef = useRef(onPaste);
  handlerRef.current = onPaste;

  useEffect(() => {
    if (!isActive || !emitter || typeof emitter.on !== "function") return;
    const onPasteEvent = (text: string) => {
      if (typeof text === "string" && text.length > 0) {
        handlerRef.current(text);
      }
    };
    emitter.on("paste", onPasteEvent);
    return () => {
      if (typeof emitter.off === "function") emitter.off("paste", onPasteEvent);
      else emitter.removeListener?.("paste", onPasteEvent);
    };
  }, [isActive, emitter]);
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

export function isAltH(input: string, key: Key): boolean {
  return Boolean(key.meta && input.toLowerCase() === "h");
}

export function isAltC(input: string, key: Key): boolean {
  return Boolean(key.meta && input.toLowerCase() === "c");
}

export function isAltE(input: string, key: Key): boolean {
  return Boolean(key.meta && input.toLowerCase() === "e");
}
