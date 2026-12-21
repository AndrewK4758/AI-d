import { Box, Text, useInput } from "ink";
import React, { useEffect, useState } from "react";
import type { ProxyTrace, ProxyTraceDetail } from "../client/uds-client.js";

export interface ProxyInspectorProps {
  proxyListen: string;
  lanes: Array<{ name: string; driver: string; state: string; active_requests: number; queued_requests: number }>;
  traces: ProxyTrace[];
  selectedDetail: ProxyTraceDetail | null;
  statusMessage: string;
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
  return d.slice(0, 6);
}

function pad(s: string, w: number): string {
  return s.length >= w ? s.slice(0, w) : s + " ".repeat(w - s.length);
}

export function ProxyInspector({
  proxyListen,
  lanes,
  traces,
  selectedDetail,
  statusMessage,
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
      <Text bold color="cyan">
        Live Proxy Inspector ({proxyListen})
      </Text>
      <Text color="gray">
        Lanes:{" "}
        {lanes.map((l) => `${l.name}(${l.driver}):${l.state}[${l.active_requests}/${l.queued_requests}]`).join("  ")}
      </Text>

      <Box marginTop={1} flexDirection="column">
        <Text bold color="white">
          {`${pad("TIME", 9)}${pad("CALLER", 13)}${pad("DIALECT", 11)}${pad("LANE", 12)}${pad("KV", 8)}${pad("TTFT", 8)}${pad("TOK/S", 7)}${pad("REPAIR", 16)}SEC`}
        </Text>
        {traces.length === 0 ? (
          <Text color="yellow">No proxy traces yet. Point an app at http://{proxyListen} to inspect live traffic.</Text>
        ) : (
          traces.slice(0, 12).map((tr, idx) => {
            const active = idx === selectedIdx;
            const repairLabel = tr.repairs.length > 0 ? tr.repairs.join(",") : "-";
            const row = `${pad(formatTime(tr.created_at_ns), 9)}${pad(tr.caller_tag, 13)}${pad(
              `${shortDialect(tr.ingress_dialect)}->${shortDialect(tr.egress_dialect)}`,
              11,
            )}${pad(tr.lane, 12)}${pad(tr.kv_prefix_status.toUpperCase(), 8)}${pad(
              `${Math.round(tr.ttft_ms)}ms`,
              8,
            )}${pad(tr.tokens_per_sec.toFixed(1), 7)}${pad(repairLabel, 16)}${tr.redaction_count}`;
            return (
              <Text key={tr.trace_id} inverse={active} color={active ? "cyan" : undefined}>
                {row}
              </Text>
            );
          })
        )}
      </Box>

      {selected && (
        <Box marginTop={1} flexDirection="column" borderStyle="single" borderColor="gray" paddingX={1}>
          <Text bold color="white">
            SELECTED: {selected.trace_id} | prefix: {selected.prefix_hash.slice(0, 12)} | hops: {selected.fallback_hops}{" "}
            | cassette: {selected.cassette_sha256 ? selected.cassette_sha256.slice(0, 12) : "none"}
          </Text>
          {selectedDetail?.raw_tool_preview ? (
            <>
              <Text color="yellow">RAW:      {selectedDetail.raw_tool_preview}</Text>
              <Text color="green">REPAIRED: {selectedDetail.repaired_tool_preview}</Text>
            </>
          ) : (
            <Text color="gray">
              model: {selected.model_requested} -&gt; {selected.model_served} | status: {selected.status_code} | repairs:{" "}
              {selected.repairs.length > 0 ? selected.repairs.join(", ") : "none"}
            </Text>
          )}
          <Text color="gray">[j/k] select | [c] Save Cassette | [r] Replay</Text>
        </Box>
      )}

      {statusMessage && (
        <Text color="green" bold>
          {statusMessage}
        </Text>
      )}
    </Box>
  );
}
