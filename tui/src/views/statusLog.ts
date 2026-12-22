export type MessageKind = "reply" | "news";
export type MessageSeverity = "info" | "error";

export interface StatusMessageEntry {
  id: number;
  kind: MessageKind;
  severity: MessageSeverity;
  text: string;
  atMs: number;
  read: boolean;
}

export interface StatusLogState {
  entries: StatusMessageEntry[];
  activeId: number | null;
  nextId: number;
}

export const MESSAGE_TTL_MS = 5000;

export function createStatusLog(): StatusLogState {
  return { entries: [], activeId: null, nextId: 1 };
}

export function pushStatusMessage(
  state: StatusLogState,
  kind: MessageKind,
  severity: MessageSeverity,
  text: string,
  nowMs = Date.now(),
): { state: StatusLogState; entry: StatusMessageEntry } {
  const clean = text.replace(/\s+/g, " ").trim();
  const entry: StatusMessageEntry = {
    id: state.nextId,
    kind,
    severity,
    text: clean,
    atMs: nowMs,
    read: !(kind === "news" && severity === "error"),
  };
  return {
    entry,
    state: {
      entries: [entry, ...state.entries].slice(0, 100),
      activeId: entry.id,
      nextId: state.nextId + 1,
    },
  };
}

export function recordStatusMessage(
  state: StatusLogState,
  severity: MessageSeverity,
  text: string,
  nowMs = Date.now(),
): StatusLogState {
  const entry: StatusMessageEntry = {
    id: state.nextId,
    kind: "news",
    severity,
    text: text.replace(/\s+/g, " ").trim(),
    atMs: nowMs,
    read: severity !== "error",
  };
  return {
    entries: [entry, ...state.entries].slice(0, 100),
    activeId: state.activeId,
    nextId: state.nextId + 1,
  };
}

export function withdrawStatusMessage(state: StatusLogState, id: number): StatusLogState {
  if (state.activeId !== id) return state;
  return { ...state, activeId: null };
}

export function markAllMessagesRead(state: StatusLogState): StatusLogState {
  if (!state.entries.some((e) => !e.read)) return state;
  return {
    ...state,
    entries: state.entries.map((e) => (e.read ? e : { ...e, read: true })),
  };
}

export function activeStatusEntry(state: StatusLogState): StatusMessageEntry | null {
  if (state.activeId === null) return null;
  return state.entries.find((e) => e.id === state.activeId) ?? null;
}

export function unreadErrorCount(state: StatusLogState): number {
  let n = 0;
  for (const e of state.entries) {
    if (!e.read && e.severity === "error") n++;
  }
  return n;
}

/**
 * MentalDesk retention on a non-chord keystroke:
 * - Reply disappears immediately on next key.
 * - Error news stays until after its 5s window, then clears on next key.
 * - Info news clears on next key if expired.
 */
export function onStatusKeyPressed(state: StatusLogState, nowMs = Date.now()): StatusLogState {
  const active = activeStatusEntry(state);
  if (!active) return state;
  if (active.kind === "reply") {
    return { ...state, activeId: null };
  }
  if (nowMs - active.atMs >= MESSAGE_TTL_MS) {
    return { ...state, activeId: null };
  }
  return state;
}

/**
 * Timer sweep: replies and info news time out after 5s; error news never auto-expires.
 */
export function expireStatusMessages(state: StatusLogState, nowMs = Date.now()): StatusLogState {
  const active = activeStatusEntry(state);
  if (!active) return state;
  if (active.kind === "news" && active.severity === "error") return state;
  if (nowMs - active.atMs >= MESSAGE_TTL_MS) {
    return { ...state, activeId: null };
  }
  return state;
}
