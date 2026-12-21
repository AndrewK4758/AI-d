import { Box, Text, useInput } from "ink";
import React, { useState } from "react";
import type { EvalRunDetail, EvalRunSummary } from "../client/uds-client.js";

export interface EvalRunnerProps {
  runs: EvalRunSummary[];
  activeDetail: EvalRunDetail | null;
  statusMessage: string;
  isActive: boolean;
  onRunEval?: (suiteName: string, mode: "replay" | "live") => void;
  onExportEval?: (evalRunId: string) => void;
}

export function EvalRunner({
  runs,
  activeDetail,
  statusMessage,
  isActive,
  onRunEval,
  onExportEval,
}: EvalRunnerProps): React.ReactElement {
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [showDiffs, setShowDiffs] = useState(false);
  const [failingOnly, setFailingOnly] = useState(false);

  const summaryRows = activeDetail?.summary_rows ?? runs[0]?.summary_rows ?? [];
  const suiteName = activeDetail?.suite_name ?? runs[0]?.suite_name ?? "tool-repair-v1";
  const allResults = activeDetail?.results ?? [];
  const failingResults = allResults.filter((r) => !r.passed);
  const visibleRows = failingOnly
    ? summaryRows.filter((r) => r.passed < r.total)
    : summaryRows;

  const clampedIdx = visibleRows.length === 0 ? 0 : Math.min(selectedIdx, visibleRows.length - 1);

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

  const col = (s: string, w: number): string => (s.length >= w ? s.slice(0, w) : s.padEnd(w));

  return (
    <Box flexDirection="column">
      <Text bold color="cyan">
        Eval &amp; Cassette Runner | Suite: {suiteName} | runs: {runs.length}
        {failingOnly ? " | FILTER: FAILING" : ""}
      </Text>

      <Text color="gray">
        {col("MODEL", 24)} {col("PASS", 7)} {col("TOOL-ACC", 9)} {col("SCHEMA", 7)} {col("P50 TTFT", 9)} {col("TOK/S", 7)} {col("COST", 7)} MODE
      </Text>

      {visibleRows.length === 0 ? (
        <Text color="yellow">
          No eval rows{failingOnly ? " matching failure filter" : " yet"}. Press [R] to run offline replay suite {suiteName}.
        </Text>
      ) : (
        visibleRows.map((row, idx) => {
          const selected = idx === clampedIdx;
          const passStr = `${row.passed}/${row.total}`;
          const accStr = `${(row.tool_accuracy * 100).toFixed(1)}%`;
          const schemaStr = `${(row.schema_validity * 100).toFixed(0)}%`;
          const ttftStr = `${row.p50_ttft_ms.toFixed(1)}ms`;
          const tokStr = row.mode === "replay" ? "n/a" : row.avg_tok_per_sec.toFixed(1);
          const costStr = `$${row.total_cost_usd.toFixed(2)}`;
          return (
            <Text key={`${row.model}-${idx}`} bold={selected} color={selected ? "white" : row.passed === row.total ? "green" : "yellow"}>
              {selected ? ">" : " "}
              {col(row.model, 23)} {col(passStr, 7)} {col(accStr, 9)} {col(schemaStr, 7)} {col(ttftStr, 9)} {col(tokStr, 7)} {col(costStr, 7)} {row.mode}
            </Text>
          );
        })
      )}

      {showDiffs && (
        <Box marginTop={1} flexDirection="column" borderStyle="single" borderColor="yellow" paddingX={1}>
          <Text bold color="yellow">
            Failing Cases ({failingResults.length})
          </Text>
          {failingResults.length === 0 ? (
            <Text color="green">All cases passed.</Text>
          ) : (
            failingResults.slice(0, 6).map((c, idx) => (
              <Text key={`${c.model}-${c.cassette_name}-${idx}`} color="red">
                - [{c.model}] {c.cassette_name}: {c.diff || "failed"}
              </Text>
            ))
          )}
        </Box>
      )}

      <Box marginTop={1}>
        <Text color="gray">
          [j/k] select  [Enter] diff failing ({failingResults.length})  [f] filter  [R] run replay  [e] export JSON
        </Text>
      </Box>

      {statusMessage && (
        <Text bold color="green">
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
