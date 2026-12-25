import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type { ProxyTrace, ProxyTraceDetail } from "../client/uds-client.js";
import { layoutColumns, type ColumnDef } from "./columns.js";
import { filterAndRank } from "./listFilter.js";
import { drainMouseEvents, isMouseSequence, stripMouseSequences, type TaggedMouseEvent } from "./mouse.js";
import { formatJsonPreview } from "./textFormat.js";
import { deriveAppSchemes, iconGlyph, useIcons, useTheme } from "./theme.js";
import { formatAge } from "./times.js";
import { TraceDetailModal } from "./TraceDetailModal.js";
import {
  IDLE_SCROLLBAR_DRAG,
  LoadStateBox,
  PaintedInput,
  ScrollRail,
  handleScrollbarMouseEvent,
  scrollTopToSelectedIndex,
  type ScrollbarDragState,
} from "./ui.js";

export interface ProxyInspectorProps {
  proxyListen: string;
  lanes: Array<{ name: string; driver: string; state: string; active_requests: number; queued_requests: number }>;
  traces: ProxyTrace[];
  selectedDetail: ProxyTraceDetail | null;
  initialSelectedTraceId?: string | null;
  innerWidth?: number;
  viewportRows?: number;
  bodyTopRow?: number;
  railCol?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  onFilterFocusChange?: (filtering: boolean) => void;
  onSelectTrace?: (traceId: string) => void;
  onInspectTrace?: (trace: ProxyTrace) => void;
  onSaveCassette?: (traceId: string) => void;
  onReplay?: (trace: ProxyTrace) => void;
  onStepPage?: (delta: -1 | 1) => void;
  onOpenHelp?: () => void;
}

function shortDialect(d: string): string {
  if (d === "anthropic_messages") return "anth";
  if (d === "openai_chat") return "oai";
  if (d === "openai_responses") return "resp";
  if (d === "gemini_rest") return "gem";
  return d.slice(0, 6);
}

export function ProxyInspector({
  proxyListen,
  lanes,
  traces,
  selectedDetail,
  initialSelectedTraceId = null,
  innerWidth = 92,
  viewportRows = 20,
  bodyTopRow = 3,
  railCol = innerWidth,
  mouseEvent = null,
  isActive,
  onFilterFocusChange,
  onSelectTrace,
  onInspectTrace,
  onSaveCassette,
  onReplay,
  onStepPage,
  onOpenHelp,
}: ProxyInspectorProps): React.ReactElement {
  const th = useTheme();
  const appSchemes = deriveAppSchemes(th);
  const icons = useIcons();
  const [filterOpen, setFilterOpen] = useState(false);
  const [filterFocused, setFilterFocused] = useState(false);
  const [filterQuery, setFilterQuery] = useState("");
  const [filterCursor, setFilterCursor] = useState(0);
  const [selectedIdx, setSelectedIdx] = useState(() => {
    if (!initialSelectedTraceId) return 0;
    const found = traces.findIndex((t) => t.trace_id === initialSelectedTraceId);
    return found >= 0 ? found : 0;
  });
  const [localInspectTrace, setLocalInspectTrace] = useState<ProxyTrace | null>(null);
  const lastMouseSeqRef = useRef(mouseEvent?.seq ?? -1);
  const scrollbarDragRef = useRef<ScrollbarDragState>(IDLE_SCROLLBAR_DRAG);
  const [draggingScrollbar, setDraggingScrollbar] = useState(false);

  useEffect(() => {
    onFilterFocusChange?.(filterOpen && filterFocused);
  }, [filterOpen, filterFocused, onFilterFocusChange]);

  const visibleTraces = useMemo(() => {
    if (!filterQuery.trim()) return traces;
    return filterAndRank(traces, filterQuery, (tr) =>
      [
        tr.caller_tag,
        `${shortDialect(tr.ingress_dialect)}->${shortDialect(tr.egress_dialect)}`,
        tr.lane,
        tr.kv_prefix_status,
        tr.repairs.join(","),
        tr.model_served,
      ].join(" "),
    );
  }, [traces, filterQuery]);

  useEffect(() => {
    if (selectedIdx >= visibleTraces.length && visibleTraces.length > 0) {
      setSelectedIdx(visibleTraces.length - 1);
    }
  }, [visibleTraces.length, selectedIdx]);

  const clampedIdx =
    visibleTraces.length === 0 ? 0 : Math.min(selectedIdx, visibleTraces.length - 1);
  const selected = visibleTraces[clampedIdx] ?? null;

  useEffect(() => {
    if (selected && onSelectTrace) {
      onSelectTrace(selected.trace_id);
    }
  }, [selected?.trace_id, onSelectTrace]);

  const maxRows = Math.max(3, viewportRows - (filterOpen ? 11 : 9));
  const scrollTop = Math.max(0, Math.min(visibleTraces.length - maxRows, clampedIdx - Math.floor(maxRows / 2)));
  const page = visibleTraces.slice(scrollTop, scrollTop + maxRows);
  const tableDataStartRow = bodyTopRow + 1 + (filterOpen ? 2 : 0) + 3;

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

    for (const ev of events) {
      const sb = handleScrollbarMouseEvent(ev, scrollbarDragRef.current, {
        railCol,
        railTopRow: tableDataStartRow,
        totalRows: visibleTraces.length,
        viewportRows: maxRows,
        scrollTop: curScrollTop,
      });
      if (sb.nextDrag.active !== scrollbarDragRef.current.active) {
        setDraggingScrollbar(sb.nextDrag.active);
      }
      scrollbarDragRef.current = sb.nextDrag;
      if (sb.handled) {
        if (sb.nextScrollTop !== undefined) {
          curScrollTop = sb.nextScrollTop;
          curIdx = scrollTopToSelectedIndex(curScrollTop, visibleTraces.length, maxRows);
          nextIdxToApply = curIdx;
          clearFilterFocus = true;
        }
        continue;
      }
      if (ev.kind === "wheel_up" && visibleTraces.length > 0) {
        curIdx = Math.max(0, curIdx - 1);
        curScrollTop = Math.max(0, Math.min(visibleTraces.length - maxRows, curIdx - Math.floor(maxRows / 2)));
        nextIdxToApply = curIdx;
      } else if (ev.kind === "wheel_down" && visibleTraces.length > 0) {
        curIdx = Math.min(visibleTraces.length - 1, curIdx + 1);
        curScrollTop = Math.max(0, Math.min(visibleTraces.length - maxRows, curIdx - Math.floor(maxRows / 2)));
        nextIdxToApply = curIdx;
      } else if (ev.kind === "press" && ev.button === "left") {
        const idx = curScrollTop + (ev.row - tableDataStartRow);
        if (idx >= curScrollTop && idx < curScrollTop + maxRows && visibleTraces[idx]) {
          curIdx = idx;
          nextIdxToApply = idx;
          clearFilterFocus = true;
        }
      }
    }

    if (nextIdxToApply !== null) {
      setSelectedIdx(nextIdxToApply);
    }
    if (clearFilterFocus) {
      setFilterFocused(false);
    }
  }, [isActive, mouseEvent, visibleTraces, clampedIdx, scrollTop, tableDataStartRow, maxRows, railCol]);

  const nowMs = Date.now();
  const columns: ColumnDef<ProxyTrace>[] = useMemo(
    () => [
      { id: "caller", header: "CALLER", kind: "name", minWidth: 10, maxWidth: 16, value: (t) => t.caller_tag },
      { id: "dialect", header: "DIALECT", kind: "text", minWidth: 9, maxWidth: 11, value: (t) => `${shortDialect(t.ingress_dialect)}->${shortDialect(t.egress_dialect)}` },
      { id: "lane", header: "LANE", kind: "text", minWidth: 8, maxWidth: 12, value: (t) => t.lane },
      { id: "kv", header: "KV", kind: "text", minWidth: 4, maxWidth: 7, value: (t) => t.kv_prefix_status.toUpperCase() },
      { id: "ttft", header: "TTFT", kind: "number", value: (t) => `${Math.round(t.ttft_ms)}ms` },
      { id: "tps", header: "TOK/S", kind: "number", value: (t) => t.tokens_per_sec.toFixed(1) },
      { id: "repair", header: "REPAIR", kind: "text", minWidth: 6, maxWidth: 16, value: (t) => (t.repairs.length > 0 ? t.repairs.join(",") : "-") },
      { id: "sec", header: "SEC", kind: "number", value: (t) => (t.redaction_count > 0 ? `${t.redaction_count}` : "0") },
      { id: "age", header: "AGE", kind: "age", value: (t) => formatAge(Math.floor(t.created_at_ns / 1_000_000), nowMs) },
    ],
    [nowMs],
  );

  const hasScroll = visibleTraces.length > maxRows;
  const tableWidth = Math.max(24, innerWidth - 2 - (hasScroll ? 2 : 0));
  const table = useMemo(() => layoutColumns(columns, visibleTraces, tableWidth), [columns, visibleTraces, tableWidth]);

  useInput(
    (input, key) => {
      if (!isActive || localInspectTrace !== null || isMouseSequence(input)) return;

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
        if (key.return || key.downArrow || key.tab) {
          setFilterFocused(false);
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
            setFilterQuery((q) => q.slice(0, filterCursor - 1) + q.slice(filterCursor));
            setFilterCursor((c) => c - 1);
            setSelectedIdx(0);
          }
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          const clean = stripMouseSequences(input).replace(/[\r\n]/g, "");
          if (clean) {
            setFilterQuery((q) => q.slice(0, filterCursor) + clean + q.slice(filterCursor));
            setFilterCursor((c) => c + clean.length);
            setSelectedIdx(0);
          }
        }
        return;
      }

      if (input === "/") {
        setFilterOpen(true);
        setFilterFocused(true);
        setFilterCursor(filterQuery.length);
      } else if (input === "?") {
        onOpenHelp?.();
      } else if (key.escape && filterOpen) {
        setFilterOpen(false);
        setFilterFocused(false);
        setFilterQuery("");
        setFilterCursor(0);
      } else if (key.leftArrow && onStepPage) {
        onStepPage(-1);
      } else if (key.rightArrow && onStepPage) {
        onStepPage(1);
      } else if ((input === "j" || key.downArrow) && visibleTraces.length > 0) {
        const step = key.shift ? Math.max(1, Math.floor(maxRows / 2)) : 1;
        setSelectedIdx((i) => Math.min(visibleTraces.length - 1, i + step));
      } else if ((input === "k" || key.upArrow) && visibleTraces.length > 0) {
        const step = key.shift ? Math.max(1, Math.floor(maxRows / 2)) : 1;
        setSelectedIdx((i) => Math.max(0, i - step));
      } else if (key.return && selected) {
        onSelectTrace?.(selected.trace_id);
        if (onInspectTrace) {
          onInspectTrace(selected);
        } else {
          setLocalInspectTrace(selected);
        }
      } else if (input === "c" && selected && onSaveCassette) {
        onSaveCassette(selected.trace_id);
      } else if (input === "r" && selected && onReplay) {
        onReplay(selected);
      }
    },
    { isActive: isActive && localInspectTrace === null },
  );

  if (localInspectTrace !== null) {
    return (
      <Box justifyContent="center" alignItems="center" width={innerWidth} flexGrow={1}>
        <TraceDetailModal
          trace={localInspectTrace}
          detail={selectedDetail}
          maxWidth={innerWidth}
          maxHeight={viewportRows}
          mouseEvent={mouseEvent}
          isActive={isActive}
          onClose={() => setLocalInspectTrace(null)}
        />
      </Box>
    );
  }

  const kvColor = (status: string): string => {
    const s = status.toLowerCase();
    if (s === "hit") return appSchemes.kvHit;
    if (s === "partial") return appSchemes.kvPartial;
    return th.readOnly;
  };

  return (
    <Box flexDirection="column" width={innerWidth} flexGrow={1}>
      <Box justifyContent="space-between" width={innerWidth} flexWrap="wrap">
        <Box gap={2} flexWrap="wrap">
          <Text bold color={th.text}>
            Proxy
          </Text>
          {/* noinspection HttpUrlsUsage */}
          <Text color={th.success}>http://{proxyListen}</Text>
          {lanes.slice(0, 3).map((l) => {
            const dotColor = l.state === "closed" ? th.success : l.state === "half_open" ? th.warning : th.error;
            return (
              <Text key={l.name}>
                <Text color={dotColor}>● </Text>
                <Text color={th.subtext}>
                  {l.name} [{l.active_requests}/{l.queued_requests}]
                </Text>
              </Text>
            );
          })}
        </Box>
      </Box>

      {filterOpen && (
        <Box marginTop={1} justifyContent="space-between" width={innerWidth}>
          <Box gap={2}>
            <Text color={th.subtext} bold>
              Search
            </Text>
            <PaintedInput
              value={filterQuery}
              cursor={filterCursor}
              placeholder="Type to filter"
              focused={filterFocused && isActive}
              maxWidth={Math.max(16, innerWidth - 22)}
            />
          </Box>
          <Text color={th.readOnly}>
            {visibleTraces.length === 0 ? "No results" : `${visibleTraces.length} trace${visibleTraces.length === 1 ? "" : "s"}`}
          </Text>
        </Box>
      )}

      <Box marginTop={1} flexDirection="column" flexGrow={1}>
        <LoadStateBox
          state={traces.length === 0 ? "empty" : "content"}
          emptyTitle="No proxy traces yet"
          // noinspection HttpUrlsUsage
          emptyHint={`Send traffic to http://${proxyListen}`}
          height={Math.max(5, maxRows)}
        >
          {visibleTraces.length === 0 ? (
            <Box minHeight={3} justifyContent="center" alignItems="center">
              <Text color={th.readOnly}>(no matches)</Text>
            </Box>
          ) : (
            <Box flexDirection="row" width={innerWidth}>
              <Box flexDirection="column" flexGrow={1}>
                <Text color={th.readOnly}>{`  ${table.headerLine}`}</Text>
                <Text color={th.border}>{`  ${"─".repeat(Math.max(1, table.headerLine.length))}`}</Text>
                {page.map((tr, localIdx) => {
                  const active = scrollTop + localIdx === clampedIdx;
                  const cells = table.formatRowCells(tr);
                  const rowBg = active ? th.activeBg : undefined;
                  return (
                    <Box key={tr.trace_id}>
                      <Text color={active ? th.gold : th.readOnly} backgroundColor={rowBg} bold={active}>
                        {iconGlyph(active ? "selected" : "blank", icons)}
                      </Text>
                      {cells.map((cell, cIdx) => {
                        const col = table.columns[cIdx]!;
                        const sep = cIdx < cells.length - 1 ? table.separator : "";
                        let fg = active ? th.text : th.subtext;
                        if (col.def.id === "dialect") fg = th.info;
                        else if (col.def.id === "kv") fg = kvColor(tr.kv_prefix_status);
                        else if (col.def.id === "ttft") fg = tr.ttft_ms < 500 ? th.success : tr.ttft_ms < 1500 ? th.warning : th.error;
                        else if (col.def.id === "repair") fg = tr.repairs.length > 0 ? th.warning : th.readOnly;
                        else if (col.def.id === "sec") fg = tr.redaction_count > 0 ? th.error : th.success;
                        else if (col.def.id === "age") fg = th.readOnly;
                        return (
                          <Text
                            key={col.def.id}
                            color={fg}
                            backgroundColor={rowBg}
                            bold={active && col.def.id === "caller"}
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
                  totalRows={visibleTraces.length}
                  viewportRows={maxRows}
                  scrollTop={scrollTop}
                  dragging={draggingScrollbar}
                />
              </Box>
            </Box>
          )}
        </LoadStateBox>
      </Box>

      {selected && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={th.border}
          paddingX={1}
          width={innerWidth}
        >
          <Box justifyContent="space-between" flexWrap="wrap">
            <Text color={th.text} bold>
              {selected.trace_id}
              <Text color={th.readOnly}>  prefix {selected.prefix_hash.slice(0, 12)}  hops {selected.fallback_hops}</Text>
            </Text>
            <Text color={selected.cassette_sha256 ? th.success : th.readOnly}>
              cassette {selected.cassette_sha256 ? selected.cassette_sha256.slice(0, 12) : "none"}
            </Text>
          </Box>
          <Text color={th.subtext}>
            {selected.model_requested} → <Text color={th.success}>{selected.model_served}</Text>
            {"  •  "}status{" "}
            <Text color={selected.status_code >= 400 ? th.error : th.success}>{selected.status_code}</Text>
            {"  •  "}tokens {selected.input_tokens}/{selected.output_tokens} ({selected.cached_tokens} cached)
            {selected.redaction_count > 0 ? (
              <Text color={th.error}>{"  •  "}{iconGlyph("shield", icons)}{selected.redaction_count} redacted</Text>
            ) : null}
          </Text>
          {selectedDetail?.raw_tool_preview ? (
            <Box marginTop={1} flexDirection="column">
              <Text color={th.warning} bold>RAW</Text>
              <Box flexDirection="column" paddingLeft={2}>
                {formatJsonPreview(selectedDetail.raw_tool_preview, Math.max(20, innerWidth - 6), 4).map((ln, idx) => (
                  <Text key={`raw-${idx}`} color={th.warning}>{ln}</Text>
                ))}
              </Box>
              <Box marginTop={1} flexDirection="column">
                <Text color={th.success} bold>REPAIRED</Text>
                <Box flexDirection="column" paddingLeft={2}>
                  {formatJsonPreview(selectedDetail.repaired_tool_preview, Math.max(20, innerWidth - 6), 4).map((ln, idx) => (
                    <Text key={`rep-${idx}`} color={th.success}>{ln}</Text>
                  ))}
                </Box>
              </Box>
            </Box>
          ) : (
            <Text color={th.readOnly}>
              repairs: {selected.repairs.length > 0 ? selected.repairs.join(", ") : "none"}
            </Text>
          )}
        </Box>
      )}
    </Box>
  );
}
