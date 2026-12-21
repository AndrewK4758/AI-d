import { Box, Text, useInput } from "ink";
import React, { useEffect, useState } from "react";
import type { ProxyTrace, ProxyTraceDetail } from "../client/uds-client.js";
import { Badge, Divider, padCol, palette } from "./theme.js";

export interface ProxyInspectorProps {
  proxyListen: string;
  lanes: Array<{ name: string; driver: string; state: string; active_requests: number; queued_requests: number }>;
  traces: ProxyTrace[];
  selectedDetail: ProxyTraceDetail | null;
  statusMessage: string;
  innerWidth?: number;
  isActive: boolean;
  onSelectTrace?: (traceId: string) => void;
  onSaveCassette?: (traceId: string) => void;
  onReplay?: (trace: ProxyTrace) => void;
}

function formatTime(ns: number): string {
  if (!ns) return "--:--:--";
  const d = new Date(Math.floor(ns / 1_000_000));
  return d.toISOString().slice(11, 19);
}

function shortDialect(d: string): string {
  if (d === "anthropic_messages") return "anth";
  if (d === "openai_chat") return "oai";
  if (d === "openai_responses") return "resp";
  if (d === "gemini_rest") return "gem";
  return d.slice(0, 6);
}

function kvColor(status: string): string {
  const s = status.toLowerCase();
  if (s === "hit") return palette.emerald;
  if (s === "partial") return palette.amber;
  return palette.muted;
}

function latencyColor(ms: number): string {
  if (ms < 500) return palette.emerald;
  if (ms < 1500) return palette.amber;
  return palette.rose;
}

export function ProxyInspector({
  proxyListen,
  lanes,
  traces,
  selectedDetail,
  statusMessage,
  innerWidth = 92,
  isActive,
  onSelectTrace,
  onSaveCassette,
  onReplay,
}: ProxyInspectorProps): React.ReactElement {
  const [selectedIdx, setSelectedIdx] = useState(0);

  useEffect(() => {
    if (selectedIdx >= traces.length && traces.length > 0) {
      setSelectedIdx(traces.length - 1);
    }
  }, [traces.length, selectedIdx]);

  const selected = traces[selectedIdx] ?? null;

  useEffect(() => {
    if (selected && onSelectTrace) {
      onSelectTrace(selected.trace_id);
    }
  }, [selected?.trace_id, onSelectTrace]);

  useInput(
    (input, key) => {
      if (!isActive) return;
      if ((input === "j" || key.downArrow) && traces.length > 0) {
        setSelectedIdx((i) => Math.min(traces.length - 1, i + 1));
      } else if ((input === "k" || key.upArrow) && traces.length > 0) {
        setSelectedIdx((i) => Math.max(0, i - 1));
      } else if (input === "c" && selected && onSaveCassette) {
        onSaveCassette(selected.trace_id);
      } else if (input === "r" && selected && onReplay) {
        onReplay(selected);
      }
    },
    { isActive },
  );

  return (
    <Box flexDirection="column">
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Text bold color={palette.accent}>
          Live Proxy Inspector
        </Text>
        <Badge label={`http://${proxyListen}`} color={palette.emerald} bg={palette.pillBg} bold />
      </Box>

      {/* Lane Health Cards */}
      <Box marginTop={1} flexWrap="wrap" gap={1}>
        {lanes.map((l) => {
          const dot = l.state === "closed" ? "●" : l.state === "half_open" ? "◐" : "○";
          const color = l.state === "closed" ? palette.emerald : l.state === "half_open" ? palette.amber : palette.rose;
          return (
            <Box
              key={l.name}
              borderStyle="round"
              borderColor={palette.border}
              paddingX={1}
              gap={1}
            >
              <Text color={color}>{dot}</Text>
              <Text bold color={palette.text}>{l.name}</Text>
              <Text color={palette.muted}>({l.driver})</Text>
              <Text color={palette.subtext}>
                {l.state} [{l.active_requests}/{l.queued_requests}]
              </Text>
            </Box>
          );
        })}
      </Box>

      <Box marginTop={1}>
        <Divider width={innerWidth} />
      </Box>

      {/* Trace Table */}
      <Box marginTop={1} flexDirection="column">
        <Text bold color={palette.subtext}>
          {`  ${padCol("TIME", 9)}${padCol("CALLER", 13)}${padCol("DIALECT", 11)}${padCol("LANE", 12)}${padCol("KV", 9)}${padCol("TTFT", 8)}${padCol("TOK/S", 7)}${padCol("REPAIR", 16)}SEC`}
        </Text>
        {traces.length === 0 ? (
          <Box
            marginTop={1}
            borderStyle="round"
            borderColor={palette.border}
            paddingX={2}
            paddingY={1}
          >
            <Text color={palette.amber}>
              No proxy traces yet. Point an app at http://{proxyListen} to inspect live traffic.
            </Text>
          </Box>
        ) : (
          traces.slice(0, 12).map((tr, idx) => {
            const active = idx === selectedIdx;
            const repairLabel = tr.repairs.length > 0 ? tr.repairs.join(",") : "-";
            const rowBg = active ? palette.activeBg : undefined;
            return (
              <Box key={tr.trace_id}>
                <Text color={active ? palette.accent : palette.muted} backgroundColor={rowBg} bold={active}>
                  {active ? "▸ " : "  "}
                </Text>
                <Text color={palette.muted} backgroundColor={rowBg}>
                  {padCol(formatTime(tr.created_at_ns), 9)}
                </Text>
                <Text color={active ? palette.text : palette.subtext} backgroundColor={rowBg} bold={active}>
                  {padCol(tr.caller_tag, 13)}
                </Text>
                <Text color={palette.accent} backgroundColor={rowBg}>
                  {padCol(`${shortDialect(tr.ingress_dialect)}->${shortDialect(tr.egress_dialect)}`, 11)}
                </Text>
                <Text color={palette.subtext} backgroundColor={rowBg}>
                  {padCol(tr.lane, 12)}
                </Text>
                <Text color={kvColor(tr.kv_prefix_status)} backgroundColor={rowBg} bold>
                  {padCol(tr.kv_prefix_status.toUpperCase(), 9)}
                </Text>
                <Text color={latencyColor(tr.ttft_ms)} backgroundColor={rowBg}>
                  {padCol(`${Math.round(tr.ttft_ms)}ms`, 8)}
                </Text>
                <Text color={palette.subtext} backgroundColor={rowBg}>
                  {padCol(tr.tokens_per_sec.toFixed(1), 7)}
                </Text>
                <Text color={tr.repairs.length > 0 ? palette.amber : palette.muted} backgroundColor={rowBg}>
                  {padCol(repairLabel, 16)}
                </Text>
                <Text color={tr.redaction_count > 0 ? palette.rose : palette.emerald} backgroundColor={rowBg}>
                  {tr.redaction_count > 0 ? `🛡 ${tr.redaction_count}` : "0"}
                </Text>
              </Box>
            );
          })
        )}
      </Box>

      {/* Detail Inspector */}
      {selected && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="round"
          borderColor={palette.border}
          paddingX={1}
        >
          <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
            <Text bold color={palette.text}>
              Trace <Text color={palette.accent}>{selected.trace_id}</Text>
              <Text color={palette.muted}>  prefix: {selected.prefix_hash.slice(0, 12)}  hops: {selected.fallback_hops}</Text>
            </Text>
            <Badge
              label={`cassette: ${selected.cassette_sha256 ? selected.cassette_sha256.slice(0, 12) : "none"}`}
              color={selected.cassette_sha256 ? palette.emerald : palette.muted}
              bg={palette.pillBg}
            />
          </Box>
          <Text color={palette.subtext}>
            model: <Text color={palette.text}>{selected.model_requested}</Text> →{" "}
            <Text color={palette.emerald}>{selected.model_served}</Text>
            {"  |  "}status:{" "}
            <Text color={selected.status_code >= 400 ? palette.rose : palette.emerald}>
              {selected.status_code}
            </Text>
            {"  |  "}tokens: {selected.input_tokens} in / {selected.output_tokens} out ({selected.cached_tokens} cached)
          </Text>
          {selectedDetail?.raw_tool_preview ? (
            <Box marginTop={1} flexDirection="column">
              <Text color={palette.amber}>
                RAW:      {selectedDetail.raw_tool_preview}
              </Text>
              <Text color={palette.emerald}>
                REPAIRED: {selectedDetail.repaired_tool_preview}
              </Text>
            </Box>
          ) : (
            <Text color={palette.muted}>
              repairs: {selected.repairs.length > 0 ? selected.repairs.join(", ") : "none"}
            </Text>
          )}
          <Box marginTop={1} gap={2}>
            <Text color={palette.muted}>
              <Text color={palette.accent}>[j/k]</Text> select  <Text color={palette.emerald}>[c]</Text> Save Cassette  <Text color={palette.violet}>[r]</Text> Replay
            </Text>
          </Box>
        </Box>
      )}

      {statusMessage && (
        <Text color={statusMessage.toLowerCase().includes("fail") ? palette.rose : palette.emerald}>
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
