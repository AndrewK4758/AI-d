import { Box, Text, useInput } from "ink";
import React, { useMemo, useState } from "react";
import type { EvalModelSummary, EvalRunDetail, EvalRunSummary } from "../client/uds-client.js";
import { layoutColumns, type ColumnDef } from "./columns.js";
import { iconGlyph, progressBar, useIcons, useTheme } from "./theme.js";
import { LoadStateBox, ScrollRail } from "./ui.js";

export interface EvalRunnerProps {
  runs: EvalRunSummary[];
  activeDetail: EvalRunDetail | null;
  innerWidth?: number;
  viewportRows?: number;
  isActive: boolean;
  onRunEval?: (suiteName: string, mode: "replay" | "live") => void;
  onExportEval?: (evalRunId: string) => void;
}

export function EvalRunner({
  runs,
  activeDetail,
  innerWidth = 92,
  viewportRows = 20,
  isActive,
  onRunEval,
  onExportEval,
}: EvalRunnerProps): React.ReactElement {
  const th = useTheme();
  const icons = useIcons();
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [showDiffs, setShowDiffs] = useState(false);
  const [failingOnly, setFailingOnly] = useState(false);

  const summaryRows = activeDetail?.summary_rows ?? runs[0]?.summary_rows ?? [];
  const suiteName = activeDetail?.suite_name ?? runs[0]?.suite_name ?? "tool-repair-v1";
  const allResults = activeDetail?.results ?? [];
  const failingResults = allResults.filter((r) => !r.passed);
  const visibleRows = failingOnly ? summaryRows.filter((r) => r.passed < r.total) : summaryRows;

  const clampedIdx = visibleRows.length === 0 ? 0 : Math.min(selectedIdx, visibleRows.length - 1);
  const maxRows = Math.max(4, viewportRows - (showDiffs ? 10 : 5));
  const scrollTop = Math.max(0, Math.min(visibleRows.length - maxRows, clampedIdx - Math.floor(maxRows / 2)));
  const page = visibleRows.slice(scrollTop, scrollTop + maxRows);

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
      if (!isActive) return;
      if (input === "j" || key.downArrow) {
        setSelectedIdx((i) => Math.min(Math.max(visibleRows.length - 1, 0), i + 1));
      } else if (input === "k" || key.upArrow) {
        setSelectedIdx((i) => Math.max(0, i - 1));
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
    <Box flexDirection="column" width={innerWidth}>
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

      <Box marginTop={1} flexDirection="column">
        <LoadStateBox
          state={visibleRows.length === 0 ? "empty" : "content"}
          emptyTitle={failingOnly ? "No failing eval rows" : "No eval runs yet"}
          emptyHint={`R run replay suite ${suiteName}`}
          height={Math.max(5, maxRows)}
        >
          <Box flexDirection="row" width={innerWidth}>
            <Box flexDirection="column" flexGrow={1}>
              <Text color={th.readOnly}>{`  ${table.headerLine}`}</Text>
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
            <ScrollRail totalRows={visibleRows.length} viewportRows={maxRows} scrollTop={scrollTop} />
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
        >
          <Text bold color={failingResults.length > 0 ? th.warning : th.success}>
            Failing cases ({failingResults.length})
          </Text>
          {failingResults.length === 0 ? (
            <Text color={th.success}>All cases passed.</Text>
          ) : (
            failingResults.slice(0, 6).map((c, idx) => (
              <Text key={`${c.model}-${c.cassette_name}-${idx}`} color={th.error}>
                • [{c.model}] {c.cassette_name}: {c.diff || "failed"}
              </Text>
            ))
          )}
        </Box>
      )}
    </Box>
  );
}
