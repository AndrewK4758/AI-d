import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useState } from "react";
import type { ProxyTrace, Session } from "../client/uds-client.js";
import { layoutColumns, shortenHome, type ColumnDef } from "./columns.js";
import {
  AID_FALLBACK_LINES,
  BRAND_COLS,
  BRAND_ROWS,
  CHART_COLS,
  CHART_ROWS,
  formatSparklineFallback,
  renderActivityChartPNG,
  renderAidBrandPNG,
} from "./homeGraphics.js";
import { KittyImage } from "./KittyImage.js";
import { filterAndRank } from "./listFilter.js";
import { Divider, iconGlyph, truncateText, useIcons, useTheme, type IconKind } from "./theme.js";
import { formatAge, formatLocalAt, formatRunning } from "./times.js";
import { InlineSpinner, LoadStateBox, PaintedInput, ScrollRail } from "./ui.js";

export interface InstancesHomeProps {
  sessions: Session[];
  proxyListen: string;
  lanes: Array<{ name: string; driver: string; state: string; active_requests: number; queued_requests: number }>;
  version?: string;
  daemonStatus?: string;
  traces?: ProxyTrace[];
  graphicsEnabled?: boolean;
  loading?: boolean;
  reloading?: boolean;
  loadError?: string;
  innerWidth: number;
  viewportRows: number;
  isActive: boolean;
  onFilterFocusChange?: (filtering: boolean) => void;
  onOpenSession: (sessionId: string) => void;
  onNewInstance: () => void;
  onForkSession: (sessionId: string) => void;
  onRequestStopSession: (session: Session) => void;
  onRefresh: () => void;
}

function statusRank(status?: string): number {
  switch (status) {
    case "waiting_approval":
      return 0;
    case "running":
      return 1;
    case "queued":
      return 2;
    case "failed":
      return 3;
    default:
      return 4;
  }
}

function statusIconKind(status?: string): IconKind {
  switch (status) {
    case "waiting_approval":
      return "approval";
    case "running":
      return "running";
    case "queued":
      return "queued";
    case "failed":
      return "failed";
    default:
      return "idle";
  }
}

function statusLabel(s: Session): string {
  switch (s.status) {
    case "waiting_approval":
      return "approval";
    case "running":
      return "running";
    case "queued":
      return s.queued_count && s.queued_count > 1 ? `queued +${s.queued_count}` : "queued";
    case "failed":
      return "failed";
    default:
      return "idle";
  }
}

function instanceDisplayName(s: Session): string {
  if (s.title && s.title.trim()) return s.title.trim();
  if (s.last_prompt && s.last_prompt.trim()) return s.last_prompt.trim();
  return s.session_id;
}

function shortModel(model?: string): string {
  if (!model) return "default";
  return model.replace(/^aid\//, "");
}

export function InstancesHome({
  sessions,
  proxyListen,
  lanes,
  version = "0.1.0",
  daemonStatus = "ok",
  traces = [],
  graphicsEnabled = false,
  loading = false,
  reloading = false,
  loadError = "",
  innerWidth,
  viewportRows,
  isActive,
  onFilterFocusChange,
  onOpenSession,
  onNewInstance,
  onForkSession,
  onRequestStopSession,
  onRefresh,
}: InstancesHomeProps): React.ReactElement {
  const th = useTheme();
  const icons = useIcons();
  const [filterOpen, setFilterOpen] = useState(false);
  const [filterFocused, setFilterFocused] = useState(false);
  const [filterQuery, setFilterQuery] = useState("");
  const [filterCursor, setFilterCursor] = useState(0);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [nowMs, setNowMs] = useState(() => Date.now());

  const hasLiveClock = useMemo(
    () => sessions.some((s) => s.status === "running" || s.status === "waiting_approval"),
    [sessions],
  );

  useEffect(() => {
    if (!hasLiveClock) return;
    const timer = setInterval(() => setNowMs(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [hasLiveClock]);

  useEffect(() => {
    onFilterFocusChange?.(filterOpen && filterFocused);
  }, [filterOpen, filterFocused, onFilterFocusChange]);

  const sortedSessions = useMemo(() => {
    return [...sessions].sort((a, b) => {
      const ra = statusRank(a.status);
      const rb = statusRank(b.status);
      if (ra !== rb) return ra - rb;
      return b.updated_at_ns - a.updated_at_ns;
    });
  }, [sessions]);

  const visibleSessions = useMemo(() => {
    if (!filterQuery.trim()) return sortedSessions;
    return filterAndRank(sortedSessions, filterQuery, (s) =>
      [
        instanceDisplayName(s),
        statusLabel(s),
        shortModel(s.active_model),
        shortenHome(s.workspace_root),
      ].join(" "),
    );
  }, [sortedSessions, filterQuery]);

  // Keep selection attached to session_id when order updates outside filtering.
  useEffect(() => {
    if (visibleSessions.length === 0) {
      setSelectedIdx(0);
      return;
    }
    if (selectedId) {
      const found = visibleSessions.findIndex((s) => s.session_id === selectedId);
      if (found >= 0) {
        if (found !== selectedIdx) setSelectedIdx(found);
        return;
      }
    }
    if (selectedIdx >= visibleSessions.length) {
      const nextIdx = visibleSessions.length - 1;
      setSelectedIdx(nextIdx);
      setSelectedId(visibleSessions[nextIdx]?.session_id ?? null);
    }
  }, [visibleSessions, selectedId, selectedIdx]);

  const clampedIdx =
    visibleSessions.length === 0 ? 0 : Math.min(selectedIdx, visibleSessions.length - 1);
  const selected = visibleSessions[clampedIdx] ?? null;

  const listRows = Math.max(4, viewportRows - (filterOpen ? 10 : 8));
  const scrollTop = Math.max(0, Math.min(visibleSessions.length - listRows, clampedIdx - Math.floor(listRows / 2)));
  const pageItems = visibleSessions.slice(scrollTop, scrollTop + listRows);

  const traceKey = useMemo(
    () =>
      traces
        .slice(0, 16)
        .map((t) => `${t.trace_id}:${Math.round(t.ttft_ms)}:${t.repairs.length}`)
        .join("|"),
    [traces],
  );
  const sessionKey = useMemo(
    () => sessions.map((s) => `${s.session_id}:${s.status ?? "idle"}`).join("|"),
    [sessions],
  );
  const brandPng = useMemo(() => (graphicsEnabled ? renderAidBrandPNG(th) : Buffer.alloc(0)), [graphicsEnabled, th.id]);
  const chartPng = useMemo(
    () => (graphicsEnabled ? renderActivityChartPNG(th, traces, sessions) : Buffer.alloc(0)),
    [graphicsEnabled, th.id, traceKey, sessionKey],
  );
  const showRightChart = innerWidth >= 84;
  const brandImageId = th.id === "ollie" ? 42 : 41;
  const chartImageId = th.id === "ollie" ? 52 : 51;

  const columns: ColumnDef<Session>[] = useMemo(
    () => [
      {
        id: "name",
        header: "INSTANCE",
        kind: "name",
        minWidth: 14,
        maxWidth: 38,
        value: (s) => instanceDisplayName(s),
      },
      {
        id: "status",
        header: "STATUS",
        kind: "text",
        minWidth: 8,
        maxWidth: 12,
        value: (s) => statusLabel(s),
      },
      {
        id: "model",
        header: "MODEL",
        kind: "text",
        minWidth: 8,
        maxWidth: 18,
        value: (s) => shortModel(s.active_model),
      },
      {
        id: "workspace",
        header: "WORKSPACE",
        kind: "path",
        minWidth: 12,
        maxWidth: 30,
        value: (s) => s.workspace_root,
      },
      {
        id: "time",
        header: "TIME",
        kind: "age",
        value: (s) => {
          if ((s.status === "running" || s.status === "waiting_approval") && s.active_started_at_ns) {
            return formatRunning(nowMs - Math.floor(s.active_started_at_ns / 1_000_000));
          }
          return formatAge(Math.floor(s.updated_at_ns / 1_000_000), nowMs);
        },
      },
    ],
    [nowMs],
  );

  const hasScrollbar = visibleSessions.length > listRows;
  const tableWidth = Math.max(24, innerWidth - 2 - (hasScrollbar ? 2 : 0));
  const layout = useMemo(
    () => layoutColumns(columns, visibleSessions, tableWidth),
    [columns, visibleSessions, tableWidth],
  );

  const runningCount = sessions.filter((s) => s.status === "running").length;
  const approvalCount = sessions.filter((s) => s.status === "waiting_approval").length;
  const queuedCount = sessions.filter((s) => s.status === "queued" || (s.queued_count ?? 0) > 0).length;

  useInput(
    (input, key) => {
      if (!isActive) return;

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
        if (key.downArrow || key.tab) {
          setFilterFocused(false);
          return;
        }
        if (key.return) {
          if (selected) onOpenSession(selected.session_id);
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
            const next = filterQuery.slice(0, filterCursor - 1) + filterQuery.slice(filterCursor);
            setFilterQuery(next);
            setFilterCursor(filterCursor - 1);
            setSelectedIdx(0);
            setSelectedId(null);
          }
          return;
        }
        if (input && !key.ctrl && !key.meta) {
          const clean = input.replace(/\r/g, "");
          if (clean) {
            const next = filterQuery.slice(0, filterCursor) + clean + filterQuery.slice(filterCursor);
            setFilterQuery(next);
            setFilterCursor(filterCursor + clean.length);
            setSelectedIdx(0);
            setSelectedId(null);
          }
        }
        return;
      }

      if (input === "/") {
        setFilterOpen(true);
        setFilterFocused(true);
        setFilterCursor(filterQuery.length);
        return;
      }
      if (key.escape && filterOpen) {
        setFilterOpen(false);
        setFilterFocused(false);
        setFilterQuery("");
        setFilterCursor(0);
        return;
      }
      if (input === "j" || key.downArrow) {
        if (visibleSessions.length > 0) {
          const next = Math.min(visibleSessions.length - 1, clampedIdx + 1);
          setSelectedIdx(next);
          setSelectedId(visibleSessions[next]?.session_id ?? null);
        }
        return;
      }
      if (input === "k" || key.upArrow) {
        if (visibleSessions.length > 0) {
          const next = Math.max(0, clampedIdx - 1);
          setSelectedIdx(next);
          setSelectedId(visibleSessions[next]?.session_id ?? null);
        }
        return;
      }
      if (key.pageDown && visibleSessions.length > 0) {
        const next = Math.min(visibleSessions.length - 1, clampedIdx + listRows);
        setSelectedIdx(next);
        setSelectedId(visibleSessions[next]?.session_id ?? null);
        return;
      }
      if (key.pageUp && visibleSessions.length > 0) {
        const next = Math.max(0, clampedIdx - listRows);
        setSelectedIdx(next);
        setSelectedId(visibleSessions[next]?.session_id ?? null);
        return;
      }
      if (key.return && selected) {
        onOpenSession(selected.session_id);
        return;
      }
      const low = input.toLowerCase();
      if (low === "n") {
        onNewInstance();
      } else if (low === "f" && selected) {
        onForkSession(selected.session_id);
      } else if (low === "x" && selected) {
        onRequestStopSession(selected);
      } else if (low === "r") {
        onRefresh();
      }
    },
    { isActive },
  );

  const loadState: "loading" | "empty" | "failed" | "content" =
    loadError && sessions.length === 0
      ? "failed"
      : loading && sessions.length === 0
        ? "loading"
        : sessions.length === 0
          ? "empty"
          : "content";

  const statusColor = (s: Session): string => {
    switch (s.status) {
      case "waiting_approval":
        return th.warning;
      case "running":
        return th.gold;
      case "queued":
        return th.info;
      case "failed":
        return th.error;
      default:
        return th.readOnly;
    }
  };

  const activityLabel =
    traces.length > 0
      ? `TTFT (${Math.min(16, traces.length)} traces)`
      : sessions.length > 0
        ? "instance status"
        : "daemon pulse";

  return (
    <Box flexDirection="column" width={innerWidth}>
      {/* Frameless 3-row AI-d hero strip (Kitty graphics in Ghostty/Kitty/WezTerm, Unicode fallback otherwise) */}
      <Box flexDirection="row" justifyContent="space-between" width={innerWidth} paddingY={0}>
        <Box flexDirection="row" gap={2} flexShrink={1}>
          <KittyImage
            imageId={brandImageId}
            cols={BRAND_COLS}
            rows={BRAND_ROWS}
            pngBytes={brandPng}
            enabled={graphicsEnabled}
            fallback={
              <Box flexDirection="column" width={BRAND_COLS} flexShrink={0}>
                {AID_FALLBACK_LINES.map((ln, idx) => (
                  <Text key={idx} color={idx === 1 ? th.gold : th.text} bold={idx === 1}>
                    {ln}
                  </Text>
                ))}
              </Box>
            }
          />
          <Box flexDirection="column" justifyContent="center">
            <Text>
              <Text bold color={th.gold}>AI-d</Text>
              <Text color={th.readOnly}>  Local AI Daemon  •  v{version}  •  </Text>
              <Text color={daemonStatus === "ok" ? th.success : th.error}>● {daemonStatus}</Text>
            </Text>
            <Box gap={1}>
              {lanes.slice(0, 3).map((l) => {
                const dotColor = l.state === "closed" ? th.success : l.state === "half_open" ? th.warning : th.error;
                return (
                  <Text key={l.name}>
                    <Text color={dotColor}>● </Text>
                    <Text color={th.subtext}>{l.name}</Text>
                  </Text>
                );
              })}
              <Text color={th.readOnly}>{"  •  "}http://{proxyListen}</Text>
            </Box>
            <Box gap={2}>
              <Text color={th.readOnly}>
                {runningCount} running
                {approvalCount > 0 ? ` · ${approvalCount} approval` : ""}
                {queuedCount > 0 ? ` · ${queuedCount} queued` : ""}
                {` · ${sessions.length} total`}
              </Text>
              {reloading ? <InlineSpinner label="Refreshing…" color={th.readOnly} /> : null}
            </Box>
          </Box>
        </Box>

        {showRightChart && (
          <Box flexDirection="column" alignItems="flex-end" flexShrink={0}>
            <KittyImage
              imageId={chartImageId}
              cols={CHART_COLS}
              rows={CHART_ROWS}
              pngBytes={chartPng}
              enabled={graphicsEnabled}
              fallback={
                <Box flexDirection="column" width={CHART_COLS} alignItems="flex-end" justifyContent="center" height={CHART_ROWS}>
                  <Text color={traces.length > 0 ? th.success : th.info}>
                    {formatSparklineFallback(traces, sessions)}
                  </Text>
                  <Text color={th.readOnly}>{activityLabel}</Text>
                </Box>
              }
            />
          </Box>
        )}
      </Box>

      <Divider width={innerWidth} />

      {/* Docked inline filter bar (Ctrl+F or /) */}
      {filterOpen && (
        <Box marginTop={1} justifyContent="space-between" width={innerWidth}>
          <Box gap={2}>
            <Text color={th.subtext} bold>
              Filter
            </Text>
            <PaintedInput
              value={filterQuery}
              cursor={filterCursor}
              placeholder="Type to filter"
              focused={filterFocused && isActive}
            />
          </Box>
          <Text color={th.readOnly}>
            {visibleSessions.length === 0
              ? "No results"
              : `${visibleSessions.length} instance${visibleSessions.length === 1 ? "" : "s"}`}
          </Text>
        </Box>
      )}

      {/* Main Instances Table */}
      <Box marginTop={1} flexDirection="column">
        <LoadStateBox
          state={loadState}
          loadingLabel="Loading agent instances…"
          emptyTitle="No agent instances yet"
          emptyHint="N new instance"
          errorText={loadError}
          height={Math.max(6, listRows)}
        >
          {visibleSessions.length === 0 ? (
            <Box flexDirection="column" minHeight={Math.max(4, listRows)} justifyContent="center" alignItems="center">
              <Text color={th.readOnly}>(no matches)</Text>
            </Box>
          ) : (
            <Box flexDirection="row" width={innerWidth}>
              <Box flexDirection="column" flexGrow={1}>
                {/* Dimmed header, no underline, no grid lines */}
                <Text color={th.readOnly}>{`  ${layout.headerLine}`}</Text>
                {pageItems.map((ses, localIdx) => {
                  const globalIdx = scrollTop + localIdx;
                  const isSel = globalIdx === clampedIdx;
                  const cells = layout.formatRowCells(ses);
                  const rowBg = isSel ? th.activeBg : undefined;
                  const stColor = statusColor(ses);
                  const icon = iconGlyph(statusIconKind(ses.status), icons);
                  return (
                    <Box key={ses.session_id}>
                      <Text color={stColor} backgroundColor={rowBg} bold={isSel}>
                        {icon}
                      </Text>
                      {cells.map((cell, cIdx) => {
                        const col = layout.columns[cIdx]!;
                        const sep = cIdx < cells.length - 1 ? layout.separator : "";
                        let fg = isSel ? th.text : th.subtext;
                        if (col.def.id === "status") fg = stColor;
                        else if (col.def.id === "workspace") fg = th.muted;
                        else if (col.def.id === "time") fg = ses.status === "running" ? th.gold : th.readOnly;
                        return (
                          <Text
                            key={col.def.id}
                            color={fg}
                            backgroundColor={rowBg}
                            bold={isSel && col.def.id === "name"}
                          >
                            {cell + sep}
                          </Text>
                        );
                      })}
                    </Box>
                  );
                })}
              </Box>
              <ScrollRail
                totalRows={visibleSessions.length}
                viewportRows={listRows}
                scrollTop={scrollTop}
              />
            </Box>
          )}
        </LoadStateBox>
      </Box>

      {/* Selected instance detail strip (exact local time + full path) */}
      {selected && (
        <Box marginTop={1}>
          <Text color={th.readOnly}>
            {truncateText(
              `${formatLocalAt(Math.floor(selected.updated_at_ns / 1_000_000), nowMs)}  •  ${selected.session_id}  •  ${selected.policy_profile}  •  ${shortenHome(selected.workspace_root)}`,
              innerWidth,
            )}
          </Text>
        </Box>
      )}
    </Box>
  );
}
