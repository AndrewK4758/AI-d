import { Box, Text, useInput } from "ink";
import React, { useState } from "react";
import type { EvalRunDetail, EvalRunSummary } from "../client/uds-client.js";
import { Badge, Divider, padCol, palette, progressBar } from "./theme.js";

export interface EvalRunnerProps {
  runs: EvalRunSummary[];
  activeDetail: EvalRunDetail | null;
  statusMessage: string;
  innerWidth?: number;
  isActive: boolean;
  onRunEval?: (suiteName: string, mode: "replay" | "live") => void;
  onExportEval?: (evalRunId: string) => void;
}

export function EvalRunner({
  runs,
  activeDetail,
  statusMessage,
  innerWidth = 92,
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

  return (
    <Box flexDirection="column">
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Box gap={1}>
          <Text bold color={palette.accent}>
            Eval &amp; Cassette Runner
          </Text>
          <Badge label={`suite: ${suiteName}`} color={palette.text} bg={palette.pillBg} />
          <Badge label={`runs: ${runs.length}`} color={palette.subtext} bg={palette.pillBg} />
        </Box>
        {failingOnly && <Badge label="FILTER: FAILING" color={palette.amber} bg={palette.pillBg} bold />}
      </Box>

      <Box marginTop={1}>
        <Divider width={innerWidth} />
      </Box>

      <Box marginTop={1} flexDirection="column">
        <Text bold color={palette.subtext}>
          {`  ${padCol("MODEL", 22)} ${padCol("SCORE", 15)} ${padCol("TOOL-ACC", 9)} ${padCol("SCHEMA", 7)} ${padCol("P50 TTFT", 9)} ${padCol("TOK/S", 7)} ${padCol("COST", 7)} MODE`}
        </Text>

        {visibleRows.length === 0 ? (
          <Box
            marginTop={1}
            borderStyle="round"
            borderColor={palette.border}
            paddingX={2}
            paddingY={1}
          >
            <Text color={palette.amber}>
              No eval rows{failingOnly ? " matching failure filter" : " yet"}. Press [R] to run offline replay suite {suiteName}.
            </Text>
          </Box>
        ) : (
          visibleRows.map((row, idx) => {
            const selected = idx === clampedIdx;
            const allPass = row.passed === row.total;
            const passColor = allPass ? palette.emerald : row.passed === 0 ? palette.rose : palette.amber;
            const bar = progressBar(row.passed, row.total, 8);
            const rowBg = selected ? palette.activeBg : undefined;
            const passStr = `${row.passed}/${row.total}`;
            const accStr = `${(row.tool_accuracy * 100).toFixed(1)}%`;
            const schemaStr = `${(row.schema_validity * 100).toFixed(0)}%`;
            const ttftStr = `${row.p50_ttft_ms.toFixed(1)}ms`;
            const tokStr = row.mode === "replay" ? "n/a" : row.avg_tok_per_sec.toFixed(1);
            const costStr = `$${row.total_cost_usd.toFixed(2)}`;
            return (
              <Box key={`${row.model}-${idx}`}>
                <Text color={selected ? palette.accent : palette.muted} backgroundColor={rowBg} bold={selected}>
                  {selected ? "▸ " : "  "}
                </Text>
                <Text color={selected ? palette.text : palette.subtext} backgroundColor={rowBg} bold={selected}>
                  {padCol(row.model, 22)}{" "}
                </Text>
                <Text color={passColor} backgroundColor={rowBg} bold>
                  {bar} {padCol(passStr, 6)}{" "}
                </Text>
                <Text color={allPass ? palette.emerald : palette.amber} backgroundColor={rowBg}>
                  {padCol(accStr, 9)}{" "}
                </Text>
                <Text color={row.schema_validity >= 1 ? palette.emerald : palette.amber} backgroundColor={rowBg}>
                  {padCol(schemaStr, 7)}{" "}
                </Text>
                <Text color={palette.subtext} backgroundColor={rowBg}>
                  {padCol(ttftStr, 9)}{" "}
                </Text>
                <Text color={palette.subtext} backgroundColor={rowBg}>
                  {padCol(tokStr, 7)}{" "}
                </Text>
                <Text color={row.total_cost_usd > 0 ? palette.amber : palette.emerald} backgroundColor={rowBg}>
                  {padCol(costStr, 7)}{" "}
                </Text>
                <Text color={palette.muted} backgroundColor={rowBg}>
                  {row.mode}
                </Text>
              </Box>
            );
          })
        )}
      </Box>

      {showDiffs && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={failingResults.length > 0 ? palette.amber : palette.emerald}
          paddingX={1}
        >
          <Text bold color={failingResults.length > 0 ? palette.amber : palette.emerald}>
            Failing Cases ({failingResults.length})
          </Text>
          {failingResults.length === 0 ? (
            <Text color={palette.emerald}>All cases passed.</Text>
          ) : (
            failingResults.slice(0, 6).map((c, idx) => (
              <Text key={`${c.model}-${c.cassette_name}-${idx}`} color={palette.rose}>
                • [{c.model}] {c.cassette_name}: {c.diff || "failed"}
              </Text>
            ))
          )}
        </Box>
      )}

      <Box marginTop={1}>
        <Text color={palette.muted}>
          <Text color={palette.accent}>[j/k]</Text> select  <Text color={palette.amber}>[Enter]</Text> diff failing ({failingResults.length})  <Text color={palette.violet}>[f]</Text> filter  <Text color={palette.emerald}>[R]</Text> run replay  <Text color={palette.subtext}>[e]</Text> export JSON
        </Text>
      </Box>

      {statusMessage && (
        <Text color={statusMessage.toLowerCase().includes("fail") ? palette.rose : palette.emerald}>
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
