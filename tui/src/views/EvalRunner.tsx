import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type { EvalModelSummary, EvalRunDetail, EvalRunSummary } from "../client/uds-client.js";
import { layoutColumns, type ColumnDef } from "./columns.js";
import { drainMouseEvents, isMouseSequence, type TaggedMouseEvent } from "./mouse.js";
import { wrapText } from "./textFormat.js";
import { iconGlyph, progressBar, useIcons, useTheme } from "./theme.js";
import {
  IDLE_SCROLLBAR_DRAG,
  LoadStateBox,
  ScrollRail,
  handleScrollbarMouseEvent,
  scrollTopToSelectedIndex,
  type ScrollbarDragState,
} from "./ui.js";

export interface EvalRunnerProps {
  runs: EvalRunSummary[];
  activeDetail: EvalRunDetail | null;
  innerWidth?: number;
  viewportRows?: number;
  bodyTopRow?: number;
  railCol?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  onRunEval?: (suiteName: string, mode: "replay" | "live") => void;
  onExportEval?: (evalRunId: string) => void;
  onStepPage?: (delta: -1 | 1) => void;
  onOpenHelp?: () => void;
}

export function EvalRunner({
  runs,
  activeDetail,
  innerWidth = 92,
  viewportRows = 20,
  bodyTopRow = 3,
  railCol = innerWidth,
  mouseEvent = null,
  isActive,
  onRunEval,
  onExportEval,
  onStepPage,
  onOpenHelp,
}: EvalRunnerProps): React.ReactElement {
  const th = useTheme();
  const icons = useIcons();
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [showDiffs, setShowDiffs] = useState(false);
  const [failingOnly, setFailingOnly] = useState(false);
  const lastMouseSeqRef = useRef(mouseEvent?.seq ?? -1);
  const scrollbarDragRef = useRef<ScrollbarDragState>(IDLE_SCROLLBAR_DRAG);
  const [draggingScrollbar, setDraggingScrollbar] = useState(false);

  const summaryRows = activeDetail?.summary_rows ?? runs[0]?.summary_rows ?? [];
  const suiteName = activeDetail?.suite_name ?? runs[0]?.suite_name ?? "tool-repair-v1";
  const allResults = activeDetail?.results ?? [];
  const failingResults = allResults.filter((r) => !r.passed);
  const visibleRows = failingOnly ? summaryRows.filter((r) => r.passed < r.total) : summaryRows;

  const clampedIdx = visibleRows.length === 0 ? 0 : Math.min(selectedIdx, visibleRows.length - 1);
  const maxRows = Math.max(3, viewportRows - (showDiffs ? 11 : 6));
  const scrollTop = Math.max(0, Math.min(visibleRows.length - maxRows, clampedIdx - Math.floor(maxRows / 2)));
  const page = visibleRows.slice(scrollTop, scrollTop + maxRows);
  const tableDataStartRow = bodyTopRow + 4;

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

    for (const ev of events) {
      const sb = handleScrollbarMouseEvent(ev, scrollbarDragRef.current, {
        railCol,
        railTopRow: tableDataStartRow,
        totalRows: visibleRows.length,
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
          curIdx = scrollTopToSelectedIndex(curScrollTop, visibleRows.length, maxRows);
          nextIdxToApply = curIdx;
        }
        continue;
      }
      if (ev.kind === "wheel_up" && visibleRows.length > 0) {
        curIdx = Math.max(0, curIdx - 1);
        curScrollTop = Math.max(0, Math.min(visibleRows.length - maxRows, curIdx - Math.floor(maxRows / 2)));
        nextIdxToApply = curIdx;
      } else if (ev.kind === "wheel_down" && visibleRows.length > 0) {
        curIdx = Math.min(visibleRows.length - 1, curIdx + 1);
        curScrollTop = Math.max(0, Math.min(visibleRows.length - maxRows, curIdx - Math.floor(maxRows / 2)));
        nextIdxToApply = curIdx;
      } else if (ev.kind === "press" && ev.button === "left") {
        const idx = curScrollTop + (ev.row - tableDataStartRow);
        if (idx >= curScrollTop && idx < curScrollTop + maxRows && visibleRows[idx]) {
          curIdx = idx;
          nextIdxToApply = idx;
        }
      }
    }

    if (nextIdxToApply !== null) {
      setSelectedIdx(nextIdxToApply);
    }
  }, [isActive, mouseEvent, visibleRows, clampedIdx, scrollTop, tableDataStartRow, maxRows, railCol]);

  const columns: ColumnDef<EvalModelSummary>[] = useMemo(
    () => [
      { id: "model", header: "MODEL", kind: "name", minWidth: 16, maxWidth: 26, value: (r) => r.model },
      { id: "score", header: "SCORE", kind: "text", minWidth: 12, maxWidth: 16, value: (r) => `${progressBar(r.passed, r.total, 6)} ${r.passed}/${r.total}` },
      { id: "tool", header: "TOOL-ACC", kind: "number", value: (r) => `${(r.tool_accuracy * 100).toFixed(1)}%` },
      { id: "schema", header: "SCHEMA", kind: "number", value: (r) => `${(r.schema_validity * 100).toFixed(0)}%` },
      { id: "ttft", header: "P50 TTFT", kind: "number", value: (r) => `${r.p50_ttft_ms.toFixed(1)}ms` },
      { id: "tps", header: "TOK/S", kind: "number", value: (r) => (r.mode === "replay" ? "n/a" : r.avg_tok_per_sec.toFixed(1)) },
      { id: "cost", header: "COST", kind: "number", value: (r) => `$${r.total_cost_usd.toFixed(2)}` },
      { id: "mode", header: "MODE", kind: "text", minWidth: 4, maxWidth: 8, value: (r) => r.mode },
    ],
    [],
  );

  const hasScroll = visibleRows.length > maxRows;
  const tableWidth = Math.max(24, innerWidth - 2 - (hasScroll ? 2 : 0));
  const table = useMemo(() => layoutColumns(columns, visibleRows, tableWidth), [columns, visibleRows, tableWidth]);

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;
      if (input === "?") {
        onOpenHelp?.();
      } else if (key.leftArrow && onStepPage) {
        onStepPage(-1);
      } else if (key.rightArrow && onStepPage) {
        onStepPage(1);
      } else if (input === "j" || key.downArrow) {
        const step = key.shift ? Math.max(1, Math.floor(maxRows / 2)) : 1;
        setSelectedIdx((i) => Math.min(Math.max(visibleRows.length - 1, 0), i + step));
      } else if (input === "k" || key.upArrow) {
        const step = key.shift ? Math.max(1, Math.floor(maxRows / 2)) : 1;
        setSelectedIdx((i) => Math.max(0, i - step));
      } else if (key.return) {
        setShowDiffs((v) => !v);
      } else if (input === "f") {
        setFailingOnly((v) => !v);
        setSelectedIdx(0);
      } else if (input === "R" && onRunEval) {
        onRunEval(suiteName, "replay");
      } else if (input === "e" && onExportEval) {
        const id = activeDetail?.eval_run_id ?? runs[0]?.eval_run_id;
        if (id) onExportEval(id);
      }
    },
    { isActive },
  );

  return (
    <Box flexDirection="column" width={innerWidth} flexGrow={1}>
      <Box justifyContent="space-between" width={innerWidth}>
        <Box gap={2}>
          <Text bold color={th.text}>
            Evals
          </Text>
          <Text color={th.readOnly}>
            suite {suiteName}  •  {runs.length} run{runs.length === 1 ? "" : "s"}
          </Text>
        </Box>
        {failingOnly && <Text color={th.warning} bold>failing only</Text>}
      </Box>

      <Box marginTop={1} flexDirection="column" flexGrow={1}>
        <LoadStateBox
          state={visibleRows.length === 0 ? "empty" : "content"}
          emptyTitle={failingOnly ? "No failing eval rows" : "No eval runs yet"}
          emptyHint={`R run replay suite ${suiteName}`}
          height={Math.max(5, maxRows)}
        >
          <Box flexDirection="row" width={innerWidth}>
            <Box flexDirection="column" flexGrow={1}>
              <Text color={th.readOnly}>{`  ${table.headerLine}`}</Text>
              <Text color={th.border}>{`  ${"─".repeat(Math.max(1, table.headerLine.length))}`}</Text>
              {page.map((row, localIdx) => {
                const selected = scrollTop + localIdx === clampedIdx;
                const allPass = row.passed === row.total;
                const passColor = allPass ? th.success : row.passed === 0 ? th.error : th.warning;
                const cells = table.formatRowCells(row);
                const rowBg = selected ? th.activeBg : undefined;
                return (
                  <Box key={`${row.model}-${localIdx}`}>
                    <Text color={selected ? th.gold : th.readOnly} backgroundColor={rowBg} bold={selected}>
                      {iconGlyph(selected ? "selected" : "blank", icons)}
                    </Text>
                    {cells.map((cell, cIdx) => {
                      const col = table.columns[cIdx]!;
                      const sep = cIdx < cells.length - 1 ? table.separator : "";
                      let fg = selected ? th.text : th.subtext;
                      if (col.def.id === "score") fg = passColor;
                      else if (col.def.id === "tool") fg = allPass ? th.success : th.warning;
                      else if (col.def.id === "schema") fg = row.schema_validity >= 1 ? th.success : th.warning;
                      else if (col.def.id === "cost") fg = row.total_cost_usd > 0 ? th.warning : th.success;
                      else if (col.def.id === "mode") fg = th.readOnly;
                      return (
                        <Text
                          key={col.def.id}
                          color={fg}
                          backgroundColor={rowBg}
                          bold={selected && col.def.id === "model"}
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
                totalRows={visibleRows.length}
                viewportRows={maxRows}
                scrollTop={scrollTop}
                dragging={draggingScrollbar}
              />
            </Box>
          </Box>
        </LoadStateBox>
      </Box>

      {showDiffs && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={failingResults.length > 0 ? th.warning : th.success}
          paddingX={1}
          width={innerWidth}
        >
          <Text bold color={failingResults.length > 0 ? th.warning : th.success}>
            Failing cases ({failingResults.length})
          </Text>
          {failingResults.length === 0 ? (
            <Text color={th.success}>All cases passed.</Text>
          ) : (
            failingResults.slice(0, 6).map((c, idx) => (
              <Box key={`${c.model}-${c.cassette_name}-${idx}`} flexDirection="column" marginTop={idx === 0 ? 0 : 1}>
                <Text color={th.error} bold>
                  ✗ [{c.model}] {c.cassette_name}
                </Text>
                <Box flexDirection="column" paddingLeft={2}>
                  {wrapText(c.diff || "failed", Math.max(16, innerWidth - 8))
                    .slice(0, 2)
                    .map((ln, lIdx) => (
                      <Text key={`fc-${idx}-${lIdx}`} color={th.subtext}>
                        {ln}
                      </Text>
                    ))}
                </Box>
              </Box>
            ))
          )}
        </Box>
      )}
    </Box>
  );
}
