import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type { Session } from "../client/uds-client.js";
import { layoutColumns, shortenHome, type ColumnDef } from "./columns.js";
import {
  AID_FALLBACK_LINES,
  BRAND_COLS,
  BRAND_ROWS,
  renderAidBrandPNG,
} from "./homeGraphics.js";
import { normalizePastedText, readClipboard } from "./clipboard.js";
import { usePasteListener } from "./keys.js";
import { KittyImage } from "./KittyImage.js";
import { filterAndRank } from "./listFilter.js";
import { drainMouseEvents, isMouseSequence, type TaggedMouseEvent } from "./mouse.js";
import { wrapText } from "./textFormat.js";
import { Divider, iconGlyph, truncateText, useIcons, useTheme, type IconKind } from "./theme.js";
import { formatAge, formatLocalAt, formatRunning } from "./times.js";
import {
  AppButton,
  IDLE_SCROLLBAR_DRAG,
  InlineSpinner,
  LoadStateBox,
  PaintedInput,
  ScrollRail,
  handleScrollbarMouseEvent,
  scrollTopToSelectedIndex,
  type ScrollbarDragState,
} from "./ui.js";

export interface InstancesHomeProps {
  sessions: Session[];
  defaultWorkspace?: string;
  defaultContextDirCount?: number;
  graphicsEnabled?: boolean;
  loading?: boolean;
  reloading?: boolean;
  loadError?: string;
  innerWidth: number;
  viewportRows: number;
  bodyTopRow?: number;
  railCol?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  onFilterFocusChange?: (filtering: boolean) => void;
  onOpenSession: (sessionId: string) => void;
  onNewInstance: () => void;
  onOpenWorkspace?: () => void;
  onEditSessionWorkspace?: (session: Session) => void;
  onForkSession: (sessionId: string) => void;
  onStopSession: (session: Session) => void;
  onRenameSession?: (session: Session) => void;
  onDeleteSession?: (session: Session) => void;
  onReadClipboard?: () => Promise<string | null>;
  onQuickDecideApproval?: (session: Session, decision: "approve_once" | "deny") => void;
  onStepPage?: (delta: -1 | 1) => void;
  onOpenHelp?: () => void;
  onRefresh: () => void;
}

function statusRank(status?: string, pinned = false): number {
  if (pinned) return -1;
  switch (status) {
    case "waiting_approval":
      return 0;
    case "running":
      return 1;
    case "queued":
      return 2;
    case "failed":
      return 3;
    default:
      return 4;
  }
}

function statusIconKind(status?: string, pinned = false): IconKind {
  if (pinned && status !== "waiting_approval") return "brand";
  switch (status) {
    case "waiting_approval":
      return "approval";
    case "running":
      return "running";
    case "queued":
      return "queued";
    case "failed":
      return "failed";
    default:
      return "idle";
  }
}

function statusLabel(s: Session, pinned = false): string {
  const base = (() => {
    switch (s.status) {
      case "waiting_approval":
        return "approval";
      case "running":
        return "running";
      case "queued":
        return s.queued_count && s.queued_count > 1 ? `queued +${s.queued_count}` : "queued";
      case "failed":
        return "failed";
      default:
        return "idle";
    }
  })();
  return pinned ? `pin·${base}` : base;
}

function instanceDisplayName(s: Session): string {
  if (s.title && s.title.trim()) return s.title.trim();
  if (s.last_prompt && s.last_prompt.trim()) return s.last_prompt.trim();
  return s.session_id;
}

function shortModel(model?: string): string {
  if (!model) return "default";
  return model.replace(/^aid\//, "");
}

function parseSearchQuery(raw: string): {
  statusFilter: string | null;
  workspaceFilter: string | null;
  text: string;
} {
  let statusFilter: string | null = null;
  let workspaceFilter: string | null = null;
  const free: string[] = [];
  for (const tok of raw.trim().split(/\s+/).filter(Boolean)) {
    const low = tok.toLowerCase();
    if (low.startsWith("s:")) statusFilter = low.slice(2);
    else if (low.startsWith("w:")) workspaceFilter = low.slice(2);
    else free.push(tok);
  }
  return { statusFilter, workspaceFilter, text: free.join(" ") };
}

export function InstancesHome({
  sessions,
  defaultWorkspace = "",
  defaultContextDirCount = 0,
  graphicsEnabled = false,
  loading = false,
  reloading = false,
  loadError = "",
  innerWidth,
  viewportRows,
  bodyTopRow = 3,
  railCol = innerWidth,
  mouseEvent = null,
  isActive,
  onFilterFocusChange,
  onOpenSession,
  onNewInstance,
  onOpenWorkspace,
  onEditSessionWorkspace,
  onForkSession,
  onStopSession,
  onRenameSession,
  onDeleteSession,
  onReadClipboard,
  onQuickDecideApproval,
  onStepPage,
  onOpenHelp,
  onRefresh,
}: InstancesHomeProps): React.ReactElement {
  const th = useTheme();
  const icons = useIcons();
  const [filterOpen, setFilterOpen] = useState(false);
  const [filterFocused, setFilterFocused] = useState(false);
  const [filterQuery, setFilterQuery] = useState("");
  const [filterCursor, setFilterCursor] = useState(0);
  const [pinnedIds, setPinnedIds] = useState<Set<string>>(() => new Set());
  const [digestOpen, setDigestOpen] = useState(false);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [nowMs, setNowMs] = useState(() => Date.now());
  const lastMouseSeqRef = useRef(mouseEvent?.seq ?? -1);
  const scrollbarDragRef = useRef<ScrollbarDragState>(IDLE_SCROLLBAR_DRAG);
  const [draggingScrollbar, setDraggingScrollbar] = useState(false);
  const lastClickRef = useRef<{ id: string; at: number } | null>(null);

  const hasLiveClock = useMemo(
    () => sessions.some((s) => s.status === "running" || s.status === "waiting_approval"),
    [sessions],
  );

  useEffect(() => {
    if (!hasLiveClock) return;
    const timer = setInterval(() => setNowMs(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [hasLiveClock]);

  useEffect(() => {
    onFilterFocusChange?.(filterOpen && filterFocused);
  }, [filterOpen, filterFocused, onFilterFocusChange]);

  const sortedSessions = useMemo(() => {
    return [...sessions].sort((a, b) => {
      const ra = statusRank(a.status, pinnedIds.has(a.session_id));
      const rb = statusRank(b.status, pinnedIds.has(b.session_id));
      if (ra !== rb) return ra - rb;
      return b.updated_at_ns - a.updated_at_ns;
    });
  }, [sessions, pinnedIds]);

  const visibleSessions = useMemo(() => {
    const parsed = parseSearchQuery(filterQuery);
    let pool = sortedSessions;
    if (parsed.statusFilter) {
      const sf = parsed.statusFilter;
      pool = pool.filter((s) => {
        if (sf === "needs" || sf === "blocked") return s.status === "waiting_approval";
        if (sf === "running" || sf === "working") return s.status === "running";
        if (sf === "queued") return s.status === "queued" || (s.queued_count ?? 0) > 0;
        if (sf === "failed") return s.status === "failed";
        if (sf === "idle") return !s.status || s.status === "idle";
        if (sf === "pinned") return pinnedIds.has(s.session_id);
        return true;
      });
    }
    if (parsed.workspaceFilter) {
      const wf = parsed.workspaceFilter;
      pool = pool.filter((s) => shortenHome(s.workspace_root).toLowerCase().includes(wf));
    }
    if (!parsed.text) return pool;
    return filterAndRank(pool, parsed.text, (s) =>
      [
        instanceDisplayName(s),
        statusLabel(s, pinnedIds.has(s.session_id)),
        shortModel(s.active_model),
        shortenHome(s.workspace_root),
      ].join(" "),
    );
  }, [sortedSessions, filterQuery, pinnedIds]);

  useEffect(() => {
    if (visibleSessions.length === 0) {
      setSelectedIdx(0);
      return;
    }
    if (selectedId) {
      const found = visibleSessions.findIndex((s) => s.session_id === selectedId);
      if (found >= 0) {
        if (found !== selectedIdx) setSelectedIdx(found);
        return;
      }
    }
    if (selectedIdx >= visibleSessions.length) {
      const nextIdx = visibleSessions.length - 1;
      setSelectedIdx(nextIdx);
      setSelectedId(visibleSessions[nextIdx]?.session_id ?? null);
    }
  }, [visibleSessions, selectedId, selectedIdx]);

  const clampedIdx =
    visibleSessions.length === 0 ? 0 : Math.min(selectedIdx, visibleSessions.length - 1);
  const selected = visibleSessions[clampedIdx] ?? null;

  const showHero = innerWidth >= 58;
  const heroOverhead = showHero ? 4 : 3;
  const digestOverhead = digestOpen && selected ? 6 + ((selected.context_dirs?.length ?? 0) > 0 ? 1 : 0) : 0;
  const listRows = Math.max(3, viewportRows - heroOverhead - (filterOpen ? 2 : 0) - digestOverhead - 3);
  const scrollTop = Math.max(0, Math.min(visibleSessions.length - listRows, clampedIdx - Math.floor(listRows / 2)));
  const pageItems = visibleSessions.slice(scrollTop, scrollTop + listRows);
  const tableDataStartRow = bodyTopRow + heroOverhead + (filterOpen ? 2 : 0) + 3;

  const columns: ColumnDef<Session>[] = useMemo(
    () => [
      {
        id: "name",
        header: "INSTANCE",
        kind: "name",
        minWidth: 12,
        maxWidth: 40,
        value: (s) => instanceDisplayName(s),
      },
      {
        id: "status",
        header: "STATUS",
        kind: "text",
        minWidth: 7,
        maxWidth: 13,
        value: (s) => statusLabel(s, pinnedIds.has(s.session_id)),
      },
      {
        id: "model",
        header: "MODEL",
        kind: "text",
        minWidth: 8,
        maxWidth: 18,
        value: (s) => shortModel(s.active_model),
      },
      {
        id: "workspace",
        header: "WORKSPACE",
        kind: "path",
        minWidth: 12,
        maxWidth: 32,
        value: (s) => s.workspace_root,
      },
      {
        id: "time",
        header: "TIME",
        kind: "age",
        value: (s) => {
          if ((s.status === "running" || s.status === "waiting_approval") && s.active_started_at_ns) {
            return formatRunning(nowMs - Math.floor(s.active_started_at_ns / 1_000_000));
          }
          return formatAge(Math.floor(s.updated_at_ns / 1_000_000), nowMs);
        },
      },
    ],
    [nowMs, pinnedIds],
  );

  const hasScrollbar = visibleSessions.length > listRows;
  const tableWidth = Math.max(24, innerWidth - 2 - (hasScrollbar ? 2 : 0));
  const layout = useMemo(
    () => layoutColumns(columns, visibleSessions, tableWidth),
    [columns, visibleSessions, tableWidth],
  );

  const brandPng = useMemo(
    () => (graphicsEnabled && showHero ? renderAidBrandPNG(th) : Buffer.alloc(0)),
    [graphicsEnabled, showHero, th.id],
  );
  const brandImageId = th.id === "ollie" ? 42 : 41;

  // Handle mouse scrollbar click/drag, wheel, and row click/double-click.
  useEffect(() => {
    if (!isActive) {
      if (mouseEvent && mouseEvent.seq > lastMouseSeqRef.current) {
        lastMouseSeqRef.current = mouseEvent.seq;
      }
      if (scrollbarDragRef.current.active) {
        scrollbarDragRef.current = IDLE_SCROLLBAR_DRAG;
        setDraggingScrollbar(false);
      }
      return;
    }
    const events = drainMouseEvents(mouseEvent, lastMouseSeqRef);
    if (events.length === 0) return;

    let curIdx = clampedIdx;
    let curScrollTop = scrollTop;
    let nextIdxToApply: number | null = null;
    let clearFilterFocus = false;
    let openId: string | null = null;

    for (const ev of events) {
      const sb = handleScrollbarMouseEvent(ev, scrollbarDragRef.current, {
        railCol,
        railTopRow: tableDataStartRow,
        totalRows: visibleSessions.length,
        viewportRows: listRows,
        scrollTop: curScrollTop,
      });
      if (sb.nextDrag.active !== scrollbarDragRef.current.active) {
        setDraggingScrollbar(sb.nextDrag.active);
      }
      scrollbarDragRef.current = sb.nextDrag;
      if (sb.handled) {
        if (sb.nextScrollTop !== undefined) {
          curScrollTop = sb.nextScrollTop;
          curIdx = scrollTopToSelectedIndex(curScrollTop, visibleSessions.length, listRows);
          nextIdxToApply = curIdx;
          clearFilterFocus = true;
        }
        continue;
      }
      if (ev.kind === "wheel_up" && visibleSessions.length > 0) {
        curIdx = Math.max(0, curIdx - 1);
        curScrollTop = Math.max(0, Math.min(visibleSessions.length - listRows, curIdx - Math.floor(listRows / 2)));
        nextIdxToApply = curIdx;
        continue;
      }
      if (ev.kind === "wheel_down" && visibleSessions.length > 0) {
        curIdx = Math.min(visibleSessions.length - 1, curIdx + 1);
        curScrollTop = Math.max(0, Math.min(visibleSessions.length - listRows, curIdx - Math.floor(listRows / 2)));
        nextIdxToApply = curIdx;
        continue;
      }
      if (ev.kind === "press" && ev.button === "left") {
        const idx = curScrollTop + (ev.row - tableDataStartRow);
        if (idx >= curScrollTop && idx < curScrollTop + listRows && visibleSessions[idx]) {
          const hit = visibleSessions[idx]!;
          curIdx = idx;
          nextIdxToApply = idx;
          clearFilterFocus = true;
          const now = Date.now();
          if (lastClickRef.current && lastClickRef.current.id === hit.session_id && now - lastClickRef.current.at <= 400) {
            lastClickRef.current = null;
            openId = hit.session_id;
          } else {
            lastClickRef.current = { id: hit.session_id, at: now };
          }
        }
      }
    }

    if (nextIdxToApply !== null) {
      setSelectedIdx(nextIdxToApply);
      setSelectedId(visibleSessions[nextIdxToApply]?.session_id ?? null);
    }
    if (clearFilterFocus) {
      setFilterFocused(false);
    }
    if (openId) {
      onOpenSession(openId);
    }
  }, [isActive, mouseEvent, visibleSessions, clampedIdx, scrollTop, tableDataStartRow, listRows, railCol, onOpenSession]);

  const runningCount = sessions.filter((s) => s.status === "running").length;
  const approvalCount = sessions.filter((s) => s.status === "waiting_approval").length;
  const queuedCount = sessions.filter((s) => s.status === "queued" || (s.queued_count ?? 0) > 0).length;

  usePasteListener(isActive && filterOpen && filterFocused, (raw) => {
    const clean = normalizePastedText(raw, true);
    if (!clean) return;
    setFilterQuery((q) => q.slice(0, filterCursor) + clean + q.slice(filterCursor));
    setFilterCursor((c) => c + clean.length);
    setSelectedIdx(0);
    setSelectedId(null);
  });

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;

      if (key.ctrl && input === "f") {
        setFilterOpen(true);
        setFilterFocused(true);
        setFilterCursor(filterQuery.length);
        return;
      }

      if (filterOpen && filterFocused) {
        if (key.escape) {
          setFilterOpen(false);
          setFilterFocused(false);
          setFilterQuery("");
          setFilterCursor(0);
          return;
        }
        if (key.downArrow || key.tab) {
          setFilterFocused(false);
          return;
        }
        if (key.return) {
          if (selected) onOpenSession(selected.session_id);
          return;
        }
        if (key.leftArrow) {
          setFilterCursor((c) => Math.max(0, c - 1));
          return;
        }
        if (key.rightArrow) {
          setFilterCursor((c) => Math.min(filterQuery.length, c + 1));
          return;
        }
        if (key.backspace || key.delete) {
          if (filterCursor > 0) {
            const next = filterQuery.slice(0, filterCursor - 1) + filterQuery.slice(filterCursor);
            setFilterQuery(next);
            setFilterCursor(filterCursor - 1);
            setSelectedIdx(0);
            setSelectedId(null);
          }
          return;
        }
        if (key.ctrl && input === "v") {
          const reader = onReadClipboard ?? readClipboard;
          reader()
            .then((clip) => {
              if (!clip) return;
              const clean = normalizePastedText(clip, true);
              if (!clean) return;
              setFilterQuery((q) => q.slice(0, filterCursor) + clean + q.slice(filterCursor));
              setFilterCursor((c) => c + clean.length);
              setSelectedIdx(0);
              setSelectedId(null);
            })
            .catch(() => {});
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          const clean = normalizePastedText(input, true);
          if (clean) {
            const next = filterQuery.slice(0, filterCursor) + clean + filterQuery.slice(filterCursor);
            setFilterQuery(next);
            setFilterCursor(filterCursor + clean.length);
            setSelectedIdx(0);
            setSelectedId(null);
          }
        }
        return;
      }

      if (input === "/") {
        setFilterOpen(true);
        setFilterFocused(true);
        setFilterCursor(filterQuery.length);
        return;
      }
      if (input === "?") {
        onOpenHelp?.();
        return;
      }
      if (key.escape && filterOpen) {
        setFilterOpen(false);
        setFilterFocused(false);
        setFilterQuery("");
        setFilterCursor(0);
        return;
      }
      if (key.escape && digestOpen) {
        setDigestOpen(false);
        return;
      }
      if (key.leftArrow && onStepPage) {
        onStepPage(-1);
        return;
      }
      if (key.rightArrow && onStepPage) {
        onStepPage(1);
        return;
      }
      if (input === "j" || key.downArrow) {
        if (visibleSessions.length > 0) {
          const next = Math.min(visibleSessions.length - 1, clampedIdx + 1);
          setSelectedIdx(next);
          setSelectedId(visibleSessions[next]?.session_id ?? null);
        }
        return;
      }
      if (input === "k" || key.upArrow) {
        if (visibleSessions.length > 0) {
          const next = Math.max(0, clampedIdx - 1);
          setSelectedIdx(next);
          setSelectedId(visibleSessions[next]?.session_id ?? null);
        }
        return;
      }
      if ((key.pageDown || (key.downArrow && key.shift)) && visibleSessions.length > 0) {
        const step = key.shift ? Math.max(1, Math.floor(listRows / 2)) : listRows;
        const next = Math.min(visibleSessions.length - 1, clampedIdx + step);
        setSelectedIdx(next);
        setSelectedId(visibleSessions[next]?.session_id ?? null);
        return;
      }
      if ((key.pageUp || (key.upArrow && key.shift)) && visibleSessions.length > 0) {
        const step = key.shift ? Math.max(1, Math.floor(listRows / 2)) : listRows;
        const next = Math.max(0, clampedIdx - step);
        setSelectedIdx(next);
        setSelectedId(visibleSessions[next]?.session_id ?? null);
        return;
      }
      if (input === " " && selected) {
        setDigestOpen((v) => !v);
        return;
      }
      if (digestOpen && selected && selected.status === "waiting_approval" && onQuickDecideApproval) {
        if (input === "1") {
          onQuickDecideApproval(selected, "approve_once");
          return;
        }
        if (input === "2") {
          onQuickDecideApproval(selected, "deny");
          return;
        }
      }
      if (key.return && selected) {
        onOpenSession(selected.session_id);
        return;
      }
      if (input === "n" || input === "N") {
        onNewInstance();
      } else if (input === "w" && onOpenWorkspace) {
        onOpenWorkspace();
      } else if (input === "W" && selected && onEditSessionWorkspace) {
        onEditSessionWorkspace(selected);
      } else if (input === "p" && selected) {
        setPinnedIds((prev) => {
          const next = new Set(prev);
          if (next.has(selected.session_id)) next.delete(selected.session_id);
          else next.add(selected.session_id);
          return next;
        });
      } else if (input === "s" && selected) {
        onStopSession(selected);
      } else if ((input === "d" || key.delete) && selected && onDeleteSession) {
        onDeleteSession(selected);
      } else if (input === "F" && selected) {
        onForkSession(selected.session_id);
      } else if (input === "R" && selected && onRenameSession) {
        onRenameSession(selected);
      } else if (input === "r") {
        onRefresh();
      }
    },
    { isActive },
  );

  const loadState: "loading" | "empty" | "failed" | "content" =
    loadError && sessions.length === 0
      ? "failed"
      : loading && sessions.length === 0
        ? "loading"
        : sessions.length === 0
          ? "empty"
          : "content";

  const statusColor = (s: Session): string => {
    switch (s.status) {
      case "waiting_approval":
        return th.warning;
      case "running":
        return th.gold;
      case "queued":
        return th.info;
      case "failed":
        return th.error;
      default:
        return th.readOnly;
    }
  };

  return (
    <Box flexDirection="column" width={innerWidth} flexGrow={1}>
      {/* Single compact AI-d brand emblem + responsive metadata header (no chart clutter) */}
      {showHero ? (
        <Box flexDirection="row" width={innerWidth} gap={2}>
          <KittyImage
            imageId={brandImageId}
            cols={BRAND_COLS}
            rows={BRAND_ROWS}
            pngBytes={brandPng}
            enabled={graphicsEnabled}
            fallback={
              <Box flexDirection="column" width={BRAND_COLS} flexShrink={0}>
                {AID_FALLBACK_LINES.map((ln, idx) => (
                  <Text key={idx} color={idx === 1 ? th.gold : th.text} bold={idx === 1}>
                    {ln}
                  </Text>
                ))}
              </Box>
            }
          />
          <Box flexDirection="column" justifyContent="center" flexShrink={1}>
            <Text bold color={th.gold}>AI-d</Text>
            <Box gap={2}>
              <Text color={th.readOnly}>
                {runningCount} running
                {approvalCount > 0 ? ` · ${approvalCount} need you` : ""}
                {queuedCount > 0 ? ` · ${queuedCount} queued` : ""}
                {` · ${sessions.length} total`}
              </Text>
              {reloading ? <InlineSpinner label="Refreshing…" color={th.readOnly} /> : null}
            </Box>
            {defaultWorkspace ? (
              <Text color={th.muted}>
                {truncateText(
                  `Workspace: ${shortenHome(defaultWorkspace)}${defaultContextDirCount > 0 ? ` (+${defaultContextDirCount} dir${defaultContextDirCount === 1 ? "" : "s"})` : ""}`,
                  Math.max(18, innerWidth - BRAND_COLS - 4),
                )}
              </Text>
            ) : null}
          </Box>
        </Box>
      ) : (
        <Box flexDirection="column" width={innerWidth}>
          <Text bold color={th.gold}>◆ AI-d</Text>
          <Text color={th.readOnly}>
            {runningCount} running
            {approvalCount > 0 ? ` · ${approvalCount} need you` : ""}
            {` · ${sessions.length} total`}
          </Text>
          {defaultWorkspace ? (
            <Text color={th.muted}>
              {truncateText(
                `${shortenHome(defaultWorkspace)}${defaultContextDirCount > 0 ? ` (+${defaultContextDirCount} dir${defaultContextDirCount === 1 ? "" : "s"})` : ""}`,
                Math.max(16, innerWidth - 2),
              )}
            </Text>
          ) : null}
        </Box>
      )}

      <Divider width={innerWidth} />

      {/* Docked inline search bar (/ or Ctrl+F; supports s:needs, s:running, s:pinned, w:<path>) */}
      {filterOpen && (
        <Box marginTop={1} justifyContent="space-between" width={innerWidth}>
          <Box gap={2} flexShrink={1}>
            <Text color={th.subtext} bold>
              Search
            </Text>
            <PaintedInput
              value={filterQuery}
              cursor={filterCursor}
              placeholder="s:needs, w:path, or text"
              focused={filterFocused && isActive}
              maxWidth={Math.max(16, innerWidth - 24)}
            />
          </Box>
          <Text color={th.readOnly}>
            {visibleSessions.length === 0
              ? "No results"
              : `${visibleSessions.length} instance${visibleSessions.length === 1 ? "" : "s"}`}
          </Text>
        </Box>
      )}

      {/* Main Instances Table */}
      <Box marginTop={1} flexDirection="column" flexGrow={1}>
        <LoadStateBox
          state={loadState}
          loadingLabel="Loading agent instances…"
          emptyTitle="No agent instances yet"
          emptyHint="n new instance"
          errorText={loadError}
          height={Math.max(5, listRows)}
        >
          {visibleSessions.length === 0 ? (
            <Box flexDirection="column" minHeight={Math.max(4, listRows)} justifyContent="center" alignItems="center">
              <Text color={th.readOnly}>(no matches)</Text>
            </Box>
          ) : (
            <Box flexDirection="row" width={innerWidth}>
              <Box flexDirection="column" flexGrow={1}>
                <Text color={th.readOnly}>{`  ${layout.headerLine}`}</Text>
                <Text color={th.border}>{`  ${"─".repeat(Math.max(1, layout.headerLine.length))}`}</Text>
                {pageItems.map((ses, localIdx) => {
                  const globalIdx = scrollTop + localIdx;
                  const isSel = globalIdx === clampedIdx;
                  const isPinned = pinnedIds.has(ses.session_id);
                  const cells = layout.formatRowCells(ses);
                  const rowBg = isSel ? th.activeBg : undefined;
                  const stColor = statusColor(ses);
                  const icon = iconGlyph(statusIconKind(ses.status, isPinned), icons);
                  return (
                    <Box key={ses.session_id}>
                      <Text color={isPinned && ses.status !== "waiting_approval" ? th.gold : stColor} backgroundColor={rowBg} bold={isSel}>
                        {icon}
                      </Text>
                      {cells.map((cell, cIdx) => {
                        const col = layout.columns[cIdx]!;
                        const sep = cIdx < cells.length - 1 ? layout.separator : "";
                        let fg = isSel ? th.text : th.subtext;
                        if (col.def.id === "status") fg = stColor;
                        else if (col.def.id === "workspace") fg = th.muted;
                        else if (col.def.id === "time") fg = ses.status === "running" ? th.gold : th.readOnly;
                        return (
                          <Text
                            key={col.def.id}
                            color={fg}
                            backgroundColor={rowBg}
                            bold={isSel && col.def.id === "name"}
                          >
                            {cell + sep}
                          </Text>
                        );
                      })}
                    </Box>
                  );
                })}
              </Box>
              <Box marginTop={2} flexShrink={0}>
                <ScrollRail
                  totalRows={visibleSessions.length}
                  viewportRows={listRows}
                  scrollTop={scrollTop}
                  dragging={draggingScrollbar}
                />
              </Box>
            </Box>
          )}
        </LoadStateBox>
      </Box>

      {/* Antigravity Digest Dock (Space toggles preview + inline 1/2 approval) or 1-line detail */}
      {selected && digestOpen ? (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={selected.status === "waiting_approval" ? th.warning : th.border}
          paddingX={1}
          width={innerWidth}
        >
          <Box justifyContent="space-between">
            <Text bold color={th.text}>
              {truncateText(instanceDisplayName(selected), Math.max(16, innerWidth - 26))}
            </Text>
            <Text color={th.readOnly}>
              {formatLocalAt(Math.floor(selected.updated_at_ns / 1_000_000), nowMs)}
            </Text>
          </Box>
          <Text>
            <Text color={th.readOnly}>Profile   </Text>
            <Text color={th.subtext}>{selected.policy_profile}</Text>
            <Text color={th.readOnly}>  •  ID </Text>
            <Text color={th.subtext}>{selected.session_id}</Text>
          </Text>
          <Text>
            <Text color={th.readOnly}>Workspace </Text>
            <Text color={th.subtext}>
              {truncateText(shortenHome(selected.workspace_root), Math.max(14, innerWidth - 16))}
            </Text>
          </Text>
          {(selected.context_dirs?.length ?? 0) > 0 ? (
            <Text>
              <Text color={th.readOnly}>Context   </Text>
              <Text color={th.info}>
                {`${selected.context_dirs!.length} extra dir${selected.context_dirs!.length === 1 ? "" : "s"}`}
              </Text>
            </Text>
          ) : null}
          {selected.last_prompt ? (
            <Box flexDirection="row">
              <Box width={10} flexShrink={0}>
                <Text color={th.readOnly}>Last      </Text>
              </Box>
              <Box flexDirection="column" flexGrow={1} flexShrink={1}>
                {wrapText(selected.last_prompt, Math.max(14, innerWidth - 16))
                  .slice(0, 2)
                  .map((ln, idx) => (
                    <Text key={`lp-${idx}`} color={th.muted}>
                      {ln}
                    </Text>
                  ))}
              </Box>
            </Box>
          ) : null}
          {selected.status === "waiting_approval" ? (
            <Box marginTop={1} justifyContent="space-between" alignItems="center">
              <Text color={th.readOnly}>R rename · d delete · s stop · F fork</Text>
              <Box gap={2}>
                <AppButton label="1 Allow once" variant="primary" />
                <AppButton label="2 Deny" variant="secondary" />
              </Box>
            </Box>
          ) : (
            <Box marginTop={1}>
              <Text color={th.readOnly}>Enter open · R rename · d delete · F fork · s stop</Text>
            </Box>
          )}
        </Box>
      ) : null}
    </Box>
  );
}
