import type { Key } from "ink";
import { useEffect, useRef } from "react";
import { isMouseSequence, stripMouseSequences, type TaggedMouseEvent } from "./mouse.js";

export function usePickerMouseWheel(
  isActive: boolean,
  mouseEvent: TaggedMouseEvent | null,
  itemCount: number,
  setSelectedIdx: (updater: (prev: number) => number) => void,
): void {
  const lastMouseSeqRef = useRef(-1);
  useEffect(() => {
    if (!isActive || !mouseEvent || mouseEvent.seq === lastMouseSeqRef.current) return;
    lastMouseSeqRef.current = mouseEvent.seq;
    const ev = mouseEvent.event;
    if (ev.kind === "wheel_up" && itemCount > 0) {
      setSelectedIdx((i) => Math.max(0, i - 1));
    } else if (ev.kind === "wheel_down" && itemCount > 0) {
      setSelectedIdx((i) => Math.min(itemCount - 1, i + 1));
    }
  }, [isActive, mouseEvent, itemCount, setSelectedIdx]);
}

export interface PickerKeyOptions {
  input: string;
  key: Key;
  itemCount: number;
  maxRows: number;
  query: string;
  cursor: number;
  setQuery: (updater: (prev: string) => string) => void;
  setCursor: (updater: (prev: number) => number) => void;
  setSelectedIdx: (updater: (prev: number) => number) => void;
  onQueryEdited?: () => void;
  onClose: () => void;
  onConfirm: () => void;
}

export function handlePickerKeyInput(opts: PickerKeyOptions): boolean {
  const {
    input,
    key,
    itemCount,
    maxRows,
    query,
    cursor,
    setQuery,
    setCursor,
    setSelectedIdx,
    onQueryEdited,
    onClose,
    onConfirm,
  } = opts;
  if (isMouseSequence(input)) return true;
  if (key.escape) {
    onClose();
    return true;
  }
  if (key.return) {
    onConfirm();
    return true;
  }
  if (key.downArrow) {
    if (itemCount > 0) setSelectedIdx((i) => Math.min(itemCount - 1, i + 1));
    return true;
  }
  if (key.upArrow) {
    if (itemCount > 0) setSelectedIdx((i) => Math.max(0, i - 1));
    return true;
  }
  if (key.pageDown && itemCount > 0) {
    setSelectedIdx((i) => Math.min(itemCount - 1, i + maxRows));
    return true;
  }
  if (key.pageUp && itemCount > 0) {
    setSelectedIdx((i) => Math.max(0, i - maxRows));
    return true;
  }
  if (key.leftArrow) {
    setCursor((c) => Math.max(0, c - 1));
    return true;
  }
  if (key.rightArrow) {
    setCursor((c) => Math.min(query.length, c + 1));
    return true;
  }
  if (key.backspace || key.delete) {
    if (cursor > 0) {
      setQuery((q) => q.slice(0, cursor - 1) + q.slice(cursor));
      setCursor((c) => c - 1);
      onQueryEdited?.();
    }
    return true;
  }
  if (input && !key.ctrl && !key.meta) {
    const clean = stripMouseSequences(input).replace(/[\r\n]/g, "");
    if (clean) {
      setQuery((q) => q.slice(0, cursor) + clean + q.slice(cursor));
      setCursor((c) => c + clean.length);
      onQueryEdited?.();
    }
    return true;
  }
  return false;
}
