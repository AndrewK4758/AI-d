import { Box, Text, useInput } from "ink";
import React, { useEffect, useState } from "react";
import type { ProxyTrace, ProxyTraceDetail } from "../client/uds-client.js";
import { Badge, Divider, padCol, useTheme } from "./theme.js";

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
  const th = useTheme();
  const [selectedIdx, setSelectedIdx] = useState(0);
  const compact = innerWidth < 74;

  const kvColor = (status: string): string => {
    const s = status.toLowerCase();
    if (s === "hit") return th.emerald;
    if (s === "partial") return th.amber;
    return th.muted;
  };

  const latencyColor = (ms: number): string => {
    if (ms < 500) return th.emerald;
    if (ms < 1500) return th.amber;
    return th.rose;
  };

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
        <Text bold color={th.gold}>
          Live Proxy Inspector
        </Text>
        <Badge label={`http://${proxyListen}`} color={th.emerald} bg={th.pillBg} bold />
      </Box>

      {/* Lane Health Chips */}
      <Box marginTop={1} flexWrap="wrap" gap={1}>
        {lanes.map((l) => {
          const dot = l.state === "closed" ? "●" : l.state === "half_open" ? "◐" : "○";
          const color = l.state === "closed" ? th.emerald : l.state === "half_open" ? th.amber : th.rose;
          return (
            <Box
              key={l.name}
              borderStyle="round"
              borderColor={th.border}
              paddingX={1}
              gap={1}
            >
              <Text color={color}>{dot}</Text>
              <Text bold color={th.text}>{l.name}</Text>
              {!compact && <Text color={th.muted}>({l.driver})</Text>}
              <Text color={th.subtext}>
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
        {compact ? (
          <Text bold color={th.subtext}>
            {`  ${padCol("CALLER", 11)}${padCol("DIALECT", 10)}${padCol("KV", 8)}${padCol("TTFT", 7)}REPAIR`}
          </Text>
        ) : (
          <Text bold color={th.subtext}>
            {`  ${padCol("TIME", 9)}${padCol("CALLER", 13)}${padCol("DIALECT", 11)}${padCol("LANE", 12)}${padCol("KV", 9)}${padCol("TTFT", 8)}${padCol("TOK/S", 7)}${padCol("REPAIR", 16)}SEC`}
          </Text>
        )}
        {traces.length === 0 ? (
          <Text color={th.amber}>
            No proxy traces yet. Point an app at http://{proxyListen} to inspect live traffic.
          </Text>
        ) : (
          traces.slice(0, compact ? 8 : 12).map((tr, idx) => {
            const active = idx === selectedIdx;
            const repairLabel = tr.repairs.length > 0 ? tr.repairs.join(",") : "-";
            const rowBg = active ? th.activeBg : undefined;
            if (compact) {
              return (
                <Box key={tr.trace_id}>
                  <Text color={active ? th.gold : th.muted} backgroundColor={rowBg} bold={active}>
                    {active ? "▸ " : "  "}
                  </Text>
                  <Text color={active ? th.text : th.subtext} backgroundColor={rowBg} bold={active}>
                    {padCol(tr.caller_tag, 11)}
                  </Text>
                  <Text color={th.accent} backgroundColor={rowBg}>
                    {padCol(`${shortDialect(tr.ingress_dialect)}->${shortDialect(tr.egress_dialect)}`, 10)}
                  </Text>
                  <Text color={kvColor(tr.kv_prefix_status)} backgroundColor={rowBg} bold>
                    {padCol(tr.kv_prefix_status.toUpperCase(), 8)}
                  </Text>
                  <Text color={latencyColor(tr.ttft_ms)} backgroundColor={rowBg}>
                    {padCol(`${Math.round(tr.ttft_ms)}ms`, 7)}
                  </Text>
                  <Text color={tr.repairs.length > 0 ? th.amber : th.muted} backgroundColor={rowBg}>
                    {padCol(repairLabel, 12)}
                  </Text>
                </Box>
              );
            }
            return (
              <Box key={tr.trace_id}>
                <Text color={active ? th.gold : th.muted} backgroundColor={rowBg} bold={active}>
                  {active ? "▸ " : "  "}
                </Text>
                <Text color={th.muted} backgroundColor={rowBg}>
                  {padCol(formatTime(tr.created_at_ns), 9)}
                </Text>
                <Text color={active ? th.text : th.subtext} backgroundColor={rowBg} bold={active}>
                  {padCol(tr.caller_tag, 13)}
                </Text>
                <Text color={th.accent} backgroundColor={rowBg}>
                  {padCol(`${shortDialect(tr.ingress_dialect)}->${shortDialect(tr.egress_dialect)}`, 11)}
                </Text>
                <Text color={th.subtext} backgroundColor={rowBg}>
                  {padCol(tr.lane, 12)}
                </Text>
                <Text color={kvColor(tr.kv_prefix_status)} backgroundColor={rowBg} bold>
                  {padCol(tr.kv_prefix_status.toUpperCase(), 9)}
                </Text>
                <Text color={latencyColor(tr.ttft_ms)} backgroundColor={rowBg}>
                  {padCol(`${Math.round(tr.ttft_ms)}ms`, 8)}
                </Text>
                <Text color={th.subtext} backgroundColor={rowBg}>
                  {padCol(tr.tokens_per_sec.toFixed(1), 7)}
                </Text>
                <Text color={tr.repairs.length > 0 ? th.amber : th.muted} backgroundColor={rowBg}>
                  {padCol(repairLabel, 16)}
                </Text>
                <Text color={tr.redaction_count > 0 ? th.rose : th.emerald} backgroundColor={rowBg}>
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
          borderColor={th.border}
          paddingX={1}
        >
          <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
            <Text bold color={th.text}>
              Trace <Text color={th.gold}>{selected.trace_id}</Text>
              <Text color={th.muted}>  prefix: {selected.prefix_hash.slice(0, 12)}  hops: {selected.fallback_hops}</Text>
            </Text>
            <Badge
              label={`cassette: ${selected.cassette_sha256 ? selected.cassette_sha256.slice(0, 12) : "none"}`}
              color={selected.cassette_sha256 ? th.emerald : th.muted}
              bg={th.pillBg}
            />
          </Box>
          <Text color={th.subtext}>
            model: <Text color={th.text}>{selected.model_requested}</Text> →{" "}
            <Text color={th.emerald}>{selected.model_served}</Text>
            {"  |  "}status:{" "}
            <Text color={selected.status_code >= 400 ? th.rose : th.emerald}>
              {selected.status_code}
            </Text>
            {"  |  "}tokens: {selected.input_tokens}/{selected.output_tokens} ({selected.cached_tokens} cached)
          </Text>
          {selectedDetail?.raw_tool_preview ? (
            <Box marginTop={1} flexDirection="column">
              <Text color={th.amber}>
                RAW:      {selectedDetail.raw_tool_preview}
              </Text>
              <Text color={th.emerald}>
                REPAIRED: {selectedDetail.repaired_tool_preview}
              </Text>
            </Box>
          ) : (
            <Text color={th.muted}>
              repairs: {selected.repairs.length > 0 ? selected.repairs.join(", ") : "none"}
            </Text>
          )}
          <Box marginTop={1}>
            <Text color={th.muted}>
              <Text color={th.gold}>[j/k]</Text> select  <Text color={th.emerald}>[c]</Text> Save Cassette  <Text color={th.teal}>[r]</Text> Replay
            </Text>
          </Box>
        </Box>
      )}

      {statusMessage && (
        <Text color={statusMessage.toLowerCase().includes("fail") ? th.rose : th.emerald}>
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
