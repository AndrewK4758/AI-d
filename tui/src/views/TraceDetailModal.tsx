import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type { ProxyTrace, ProxyTraceDetail } from "../client/uds-client.js";
import { drainMouseEvents, isMouseSequence, type TaggedMouseEvent } from "./mouse.js";
import { wrapText } from "./textFormat.js";
import { truncateText, useTheme } from "./theme.js";
import { AppButton, ScrollRail } from "./ui.js";

export type TraceDetailSection = "all" | "request" | "response";

const SECTION_ORDER: TraceDetailSection[] = ["all", "request", "response"];

export interface TraceDetailModalProps {
  trace: ProxyTrace;
  detail: ProxyTraceDetail | null;
  maxWidth?: number;
  maxHeight?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  onClose: () => void;
}

interface RenderLine {
  kind: "heading" | "body" | "muted" | "spacer";
  text: string;
}

function formatPreviewLines(raw: string, width: number): string[] {
  if (!raw || !raw.trim()) {
    return ["(empty)"];
  }
  const safeW = Math.max(12, width);
  try {
    const parsed: unknown = JSON.parse(raw);
    return wrapText(JSON.stringify(parsed, null, 2), safeW);
  } catch {
    return wrapText(raw, safeW);
  }
}

function buildSectionLines(
  section: TraceDetailSection,
  detail: ProxyTraceDetail,
  width: number,
): RenderLine[] {
  const out: RenderLine[] = [];
  const pushBlock = (heading: string, content: string, first: boolean) => {
    if (!first) out.push({ kind: "spacer", text: "" });
    out.push({ kind: "heading", text: heading });
    for (const ln of formatPreviewLines(content, width)) {
      out.push({ kind: content && content.trim() ? "body" : "muted", text: ln });
    }
  };

  if (section === "all") {
    pushBlock("REQUEST", detail.request_preview, true);
    pushBlock("RESPONSE", detail.response_preview, false);
    if (detail.raw_tool_preview && detail.raw_tool_preview.trim()) {
      pushBlock("RAW TOOL", detail.raw_tool_preview, false);
    }
    if (detail.repaired_tool_preview && detail.repaired_tool_preview.trim()) {
      pushBlock("REPAIRED TOOL", detail.repaired_tool_preview, false);
    }
  } else if (section === "request") {
    pushBlock("REQUEST", detail.request_preview, true);
  } else {
    pushBlock("RESPONSE", detail.response_preview, true);
  }
  return out;
}

export function TraceDetailModal({
  trace,
  detail,
  maxWidth = 92,
  maxHeight = 28,
  mouseEvent = null,
  isActive,
  onClose,
}: TraceDetailModalProps): React.ReactElement {
  const th = useTheme();
  const [section, setSection] = useState<TraceDetailSection>("all");
  const [scrollTop, setScrollTop] = useState(0);
  const lastMouseSeqRef = useRef(mouseEvent?.seq ?? -1);

  const boxWidth = Math.max(36, Math.min(maxWidth - 4, 108));
  const innerWidth = Math.max(24, boxWidth - 8);
  const viewportLines = Math.max(4, maxHeight - 10);

  const readyDetail = detail && detail.trace.trace_id === trace.trace_id ? detail : null;
  const lines = useMemo(
    () => (readyDetail ? buildSectionLines(section, readyDetail, innerWidth) : []),
    [readyDetail, section, innerWidth],
  );
  const maxScroll = Math.max(0, lines.length - viewportLines);
  const clampedScroll = Math.max(0, Math.min(scrollTop, maxScroll));
  const page = lines.slice(clampedScroll, clampedScroll + viewportLines);

  useEffect(() => {
    setScrollTop(0);
  }, [trace.trace_id, section]);

  useEffect(() => {
    if (scrollTop > maxScroll) {
      setScrollTop(maxScroll);
    }
  }, [scrollTop, maxScroll]);

  useEffect(() => {
    if (!isActive) {
      if (mouseEvent && mouseEvent.seq > lastMouseSeqRef.current) {
        lastMouseSeqRef.current = mouseEvent.seq;
      }
      return;
    }
    const events = drainMouseEvents(mouseEvent, lastMouseSeqRef);
    if (events.length === 0) return;
    let delta = 0;
    for (const ev of events) {
      if (ev.kind === "wheel_up") delta -= 1;
      else if (ev.kind === "wheel_down") delta += 1;
    }
    if (delta !== 0) {
      setScrollTop((s) => Math.max(0, Math.min(maxScroll, s + delta)));
    }
  }, [isActive, mouseEvent, maxScroll]);

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;
      if (key.escape || input === "q") {
        onClose();
        return;
      }
      if (key.tab) {
        setSection((cur) => {
          const idx = SECTION_ORDER.indexOf(cur);
          const next = SECTION_ORDER[(idx + 1) % SECTION_ORDER.length]!;
          return next;
        });
        return;
      }
      const pageStep = Math.max(1, Math.floor(viewportLines / 2));
      if (input === "j" || key.downArrow) {
        const step = key.shift ? pageStep : 1;
        setScrollTop((s) => Math.min(maxScroll, s + step));
      } else if (input === "k" || key.upArrow) {
        const step = key.shift ? pageStep : 1;
        setScrollTop((s) => Math.max(0, s - step));
      } else if (key.pageDown || (key.ctrl && input === "d")) {
        setScrollTop((s) => Math.min(maxScroll, s + pageStep));
      } else if (key.pageUp || (key.ctrl && input === "u")) {
        setScrollTop((s) => Math.max(0, s - pageStep));
      } else if (input === "g") {
        setScrollTop(0);
      } else if (input === "G") {
        setScrollTop(maxScroll);
      }
    },
    { isActive },
  );

  const rangeStart = lines.length === 0 ? 0 : clampedScroll + 1;
  const rangeEnd = lines.length === 0 ? 0 : Math.min(lines.length, clampedScroll + page.length);
  const metaText = truncateText(
    `${trace.caller_tag}  ${trace.ingress_dialect} -> ${trace.egress_dialect}  ${trace.model_requested} -> ${trace.model_served}  status ${trace.status_code}  tok ${trace.input_tokens}/${trace.output_tokens}  redacted ${trace.redaction_count}`,
    Math.max(20, boxWidth - 6),
  );

  return (
    <Box
      flexDirection="column"
      borderStyle="round"
      borderColor={th.border}
      paddingX={2}
      paddingY={1}
      width={boxWidth}
    >
      <Box justifyContent="space-between">
        <Text bold color={th.text}>
          {`Trace ${trace.trace_id}`}
        </Text>
        <Box gap={2}>
          {SECTION_ORDER.map((sec) => {
            const label = sec === "all" ? "All" : sec === "request" ? "Request" : "Response";
            const active = section === sec;
            return (
              <Text key={sec} bold={active} color={active ? th.gold : th.readOnly}>
                {active ? `[${label}]` : label}
              </Text>
            );
          })}
        </Box>
      </Box>

      <Text color={th.subtext}>{metaText}</Text>

      <Box marginTop={1} flexDirection="row" minHeight={viewportLines}>
        <Box flexDirection="column" flexGrow={1}>
          {readyDetail === null ? (
            <Text color={th.readOnly}>Loading trace detail…</Text>
          ) : (
            page.map((ln, idx) => {
              const color =
                ln.kind === "heading"
                  ? th.gold
                  : ln.kind === "muted"
                    ? th.readOnly
                    : th.text;
              return (
                <Text key={`td-${clampedScroll + idx}`} color={color} bold={ln.kind === "heading"}>
                  {ln.text || " "}
                </Text>
              );
            })
          )}
        </Box>
        {readyDetail !== null && (
          <ScrollRail
            totalRows={lines.length}
            viewportRows={viewportLines}
            scrollTop={clampedScroll}
          />
        )}
      </Box>

      <Box marginTop={1} justifyContent="space-between">
        <Text color={th.readOnly}>
          {`lines ${rangeStart}-${rangeEnd} / ${lines.length}  •  Tab section  j/k scroll`}
        </Text>
        <AppButton label="Esc Close" variant="secondary" />
      </Box>
    </Box>
  );
}
