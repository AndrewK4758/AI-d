import { Box, Text, useInput } from "ink";
import React, { useState } from "react";
import type { EvalRunDetail, EvalRunSummary } from "../client/uds-client.js";
import { Badge, Divider, padCol, progressBar, useTheme } from "./theme.js";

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
  const th = useTheme();
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [showDiffs, setShowDiffs] = useState(false);
  const [failingOnly, setFailingOnly] = useState(false);
  const compact = innerWidth < 74;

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
          <Text bold color={th.gold}>
            Eval &amp; Cassette Runner
          </Text>
          <Badge label={`suite: ${suiteName}`} color={th.text} bg={th.pillBg} />
          <Badge label={`runs: ${runs.length}`} color={th.subtext} bg={th.pillBg} />
        </Box>
        {failingOnly && <Badge label="FILTER: FAILING" color={th.amber} bg={th.pillBg} bold />}
      </Box>

      <Box marginTop={1}>
        <Divider width={innerWidth} />
      </Box>

      <Box marginTop={1} flexDirection="column">
        {compact ? (
          <Text bold color={th.subtext}>
            {`  ${padCol("MODEL", 18)} ${padCol("SCORE", 13)} TOOL`}
          </Text>
        ) : (
          <Text bold color={th.subtext}>
            {`  ${padCol("MODEL", 22)} ${padCol("SCORE", 15)} ${padCol("TOOL-ACC", 9)} ${padCol("SCHEMA", 7)} ${padCol("P50 TTFT", 9)} ${padCol("TOK/S", 7)} ${padCol("COST", 7)} MODE`}
          </Text>
        )}

        {visibleRows.length === 0 ? (
          <Text color={th.amber}>
            No eval rows{failingOnly ? " matching failure filter" : " yet"}. Press [R] to run offline replay suite {suiteName}.
          </Text>
        ) : (
          visibleRows.map((row, idx) => {
            const selected = idx === clampedIdx;
            const allPass = row.passed === row.total;
            const passColor = allPass ? th.emerald : row.passed === 0 ? th.rose : th.amber;
            const bar = progressBar(row.passed, row.total, compact ? 6 : 8);
            const rowBg = selected ? th.activeBg : undefined;
            const passStr = `${row.passed}/${row.total}`;
            const accStr = `${(row.tool_accuracy * 100).toFixed(1)}%`;
            const schemaStr = `${(row.schema_validity * 100).toFixed(0)}%`;
            const ttftStr = `${row.p50_ttft_ms.toFixed(1)}ms`;
            const tokStr = row.mode === "replay" ? "n/a" : row.avg_tok_per_sec.toFixed(1);
            const costStr = `$${row.total_cost_usd.toFixed(2)}`;
            if (compact) {
              return (
                <Box key={`${row.model}-${idx}`}>
                  <Text color={selected ? th.gold : th.muted} backgroundColor={rowBg} bold={selected}>
                    {selected ? "▸ " : "  "}
                  </Text>
                  <Text color={selected ? th.text : th.subtext} backgroundColor={rowBg} bold={selected}>
                    {padCol(row.model, 18)}{" "}
                  </Text>
                  <Text color={passColor} backgroundColor={rowBg} bold>
                    {bar} {padCol(passStr, 5)}{" "}
                  </Text>
                  <Text color={allPass ? th.emerald : th.amber} backgroundColor={rowBg}>
                    {accStr}
                  </Text>
                </Box>
              );
            }
            return (
              <Box key={`${row.model}-${idx}`}>
                <Text color={selected ? th.gold : th.muted} backgroundColor={rowBg} bold={selected}>
                  {selected ? "▸ " : "  "}
                </Text>
                <Text color={selected ? th.text : th.subtext} backgroundColor={rowBg} bold={selected}>
                  {padCol(row.model, 22)}{" "}
                </Text>
                <Text color={passColor} backgroundColor={rowBg} bold>
                  {bar} {padCol(passStr, 6)}{" "}
                </Text>
                <Text color={allPass ? th.emerald : th.amber} backgroundColor={rowBg}>
                  {padCol(accStr, 9)}{" "}
                </Text>
                <Text color={row.schema_validity >= 1 ? th.emerald : th.amber} backgroundColor={rowBg}>
                  {padCol(schemaStr, 7)}{" "}
                </Text>
                <Text color={th.subtext} backgroundColor={rowBg}>
                  {padCol(ttftStr, 9)}{" "}
                </Text>
                <Text color={th.subtext} backgroundColor={rowBg}>
                  {padCol(tokStr, 7)}{" "}
                </Text>
                <Text color={row.total_cost_usd > 0 ? th.amber : th.emerald} backgroundColor={rowBg}>
                  {padCol(costStr, 7)}{" "}
                </Text>
                <Text color={th.muted} backgroundColor={rowBg}>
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
          borderColor={failingResults.length > 0 ? th.amber : th.emerald}
          paddingX={1}
        >
          <Text bold color={failingResults.length > 0 ? th.amber : th.emerald}>
            Failing Cases ({failingResults.length})
          </Text>
          {failingResults.length === 0 ? (
            <Text color={th.emerald}>All cases passed.</Text>
          ) : (
            failingResults.slice(0, 6).map((c, idx) => (
              <Text key={`${c.model}-${c.cassette_name}-${idx}`} color={th.rose}>
                • [{c.model}] {c.cassette_name}: {c.diff || "failed"}
              </Text>
            ))
          )}
        </Box>
      )}

      <Box marginTop={1}>
        <Text color={th.muted}>
          <Text color={th.gold}>[j/k]</Text> select  <Text color={th.amber}>[Enter]</Text> diff failing ({failingResults.length})  <Text color={th.teal}>[f]</Text> filter  <Text color={th.emerald}>[R]</Text> run replay  <Text color={th.subtext}>[e]</Text> export JSON
        </Text>
      </Box>

      {statusMessage && (
        <Text color={statusMessage.toLowerCase().includes("fail") ? th.rose : th.emerald}>
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
