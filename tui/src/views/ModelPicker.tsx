import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import type { ProxyModelInfo } from "../client/uds-client.js";
import { layoutColumns, type ColumnDef } from "./columns.js";
import { filterAndRank } from "./listFilter.js";
import { isMouseSequence, stripMouseSequences, type TaggedMouseEvent } from "./mouse.js";
import { formatCtx, useTheme } from "./theme.js";
import { AlertBlock, AppButton, PaintedInput, ScrollRail } from "./ui.js";

export interface ModelPickerProps {
  models: ProxyModelInfo[];
  activeModel: string;
  maxWidth?: number;
  maxHeight?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  onSelect: (modelId: string) => void;
  onRefresh: () => void;
  onClose: () => void;
}

interface PickerEntry {
  id: string;
  label: string;
  ctx: string;
  caps: string;
  state: string;
}

export function ModelPicker({
  models,
  activeModel,
  maxWidth = 80,
  maxHeight = 26,
  mouseEvent = null,
  isActive,
  onSelect,
  onRefresh,
  onClose,
}: ModelPickerProps): React.ReactElement {
  const th = useTheme();
  const [query, setQuery] = useState("");
  const [cursor, setCursor] = useState(0);
  const [alert, setAlert] = useState("");
  const lastMouseSeqRef = useRef(-1);

  const boxWidth = Math.max(38, Math.min(70, maxWidth - 4));
  const maxRows = Math.max(3, Math.min(10, maxHeight - 10));

  const entries: PickerEntry[] = useMemo(() => {
    const out: PickerEntry[] = [
      { id: "", label: "default (config route)", ctx: "", caps: "", state: activeModel === "" ? "active" : "" },
    ];
    for (const m of models) {
      const caps: string[] = [];
      if (m.tools) caps.push("tools");
      if (m.vision) caps.push("vision");
      if (m.embedding) caps.push("embed");
      const st = m.id === activeModel ? "active" : m.loaded ? "loaded" : "idle";
      out.push({
        id: m.id,
        label: m.id,
        ctx: formatCtx(m.contextWindow),
        caps: caps.join(" "),
        state: st,
      });
    }
    return out;
  }, [models, activeModel]);

  const filtered = useMemo(
    () => filterAndRank(entries, query, (e) => `${e.label} ${e.ctx} ${e.caps} ${e.state}`),
    [entries, query],
  );

  const [selectedIdx, setSelectedIdx] = useState(() => {
    const idx = entries.findIndex((e) => e.id === activeModel);
    return idx >= 0 ? idx : 0;
  });

  useEffect(() => {
    if (query.length > 0) setSelectedIdx(0);
  }, [query]);

  useEffect(() => {
    if (selectedIdx >= filtered.length) {
      setSelectedIdx(Math.max(0, filtered.length - 1));
    }
  }, [filtered.length, selectedIdx]);

  useEffect(() => {
    if (!isActive || !mouseEvent || mouseEvent.seq === lastMouseSeqRef.current) return;
    lastMouseSeqRef.current = mouseEvent.seq;
    const ev = mouseEvent.event;
    if (ev.kind === "wheel_up" && filtered.length > 0) {
      setSelectedIdx((i) => Math.max(0, i - 1));
    } else if (ev.kind === "wheel_down" && filtered.length > 0) {
      setSelectedIdx((i) => Math.min(filtered.length - 1, i + 1));
    }
  }, [isActive, mouseEvent, filtered.length]);

  const clampedIdx = filtered.length === 0 ? 0 : Math.min(selectedIdx, filtered.length - 1);
  const scrollTop = Math.max(0, Math.min(filtered.length - maxRows, clampedIdx - Math.floor(maxRows / 2)));
  const page = filtered.slice(scrollTop, scrollTop + maxRows);

  const columns: ColumnDef<PickerEntry>[] = useMemo(
    () => [
      { id: "model", header: "MODEL", kind: "name", minWidth: 14, maxWidth: 28, value: (e) => e.label },
      { id: "ctx", header: "CTX", kind: "number", value: (e) => e.ctx },
      { id: "caps", header: "CAPS", kind: "text", minWidth: 6, maxWidth: 14, value: (e) => e.caps },
      { id: "state", header: "STATE", kind: "text", minWidth: 6, maxWidth: 8, value: (e) => e.state },
    ],
    [],
  );

  const hasScroll = filtered.length > maxRows;
  const listWidth = Math.max(24, boxWidth - 6 - (hasScroll ? 2 : 0));
  const table = useMemo(() => layoutColumns(columns, filtered, listWidth), [columns, filtered, listWidth]);

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;
      if (key.escape) {
        onClose();
        return;
      }
      if (key.ctrl && input === "r") {
        onRefresh();
        setAlert("Refreshing models from proxy…");
        return;
      }
      if (key.return) {
        const picked = filtered[clampedIdx];
        if (picked) {
          onSelect(picked.id);
          onClose();
        }
        return;
      }
      if (key.downArrow) {
        if (filtered.length > 0) setSelectedIdx((i) => Math.min(filtered.length - 1, i + 1));
        return;
      }
      if (key.upArrow) {
        if (filtered.length > 0) setSelectedIdx((i) => Math.max(0, i - 1));
        return;
      }
      if (key.pageDown && filtered.length > 0) {
        setSelectedIdx((i) => Math.min(filtered.length - 1, i + maxRows));
        return;
      }
      if (key.pageUp && filtered.length > 0) {
        setSelectedIdx((i) => Math.max(0, i - maxRows));
        return;
      }
      if (key.leftArrow) {
        setCursor((c) => Math.max(0, c - 1));
        return;
      }
      if (key.rightArrow) {
        setCursor((c) => Math.min(query.length, c + 1));
        return;
      }
      if (key.backspace || key.delete) {
        if (cursor > 0) {
          setQuery((q) => q.slice(0, cursor - 1) + q.slice(cursor));
          setCursor((c) => c - 1);
          setAlert("");
        }
        return;
      }
      if (input && !key.ctrl && !key.meta) {
        const clean = stripMouseSequences(input).replace(/\r|\n/g, "");
        if (clean) {
          setQuery((q) => q.slice(0, cursor) + clean + q.slice(cursor));
          setCursor((c) => c + clean.length);
          setAlert("");
        }
      }
    },
    { isActive },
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
          Select model
        </Text>
        <Text color={th.readOnly}>{models.length} discovered</Text>
      </Box>

      <Box marginTop={1}>
        <PaintedInput
          value={query}
          cursor={cursor}
          placeholder="Type to filter"
          focused={isActive}
          maxWidth={Math.max(16, boxWidth - 6)}
        />
      </Box>

      <Box marginTop={1} flexDirection="row">
        <Box flexDirection="column" flexGrow={1}>
          {filtered.length === 0 ? (
            <Box minHeight={3} justifyContent="center" alignItems="center">
              <Text color={th.readOnly}>(no matches)</Text>
            </Box>
          ) : (
            <>
              <Text color={th.readOnly}>{table.headerLine}</Text>
              {page.map((entry, localIdx) => {
                const isSel = scrollTop + localIdx === clampedIdx;
                const cells = table.formatRowCells(entry);
                const rowBg = isSel ? th.activeBg : undefined;
                return (
                  <Box key={entry.id || "__default__"}>
                    {cells.map((cell, cIdx) => {
                      const col = table.columns[cIdx]!;
                      const sep = cIdx < cells.length - 1 ? table.separator : "";
                      let fg = isSel ? th.text : th.subtext;
                      if (col.def.id === "state") {
                        fg = entry.state === "active" ? th.success : entry.state === "loaded" ? th.gold : th.readOnly;
                      } else if (col.def.id === "ctx") {
                        fg = th.info;
                      }
                      return (
                        <Text
                          key={col.def.id}
                          color={fg}
                          backgroundColor={rowBg}
                          bold={isSel && col.def.id === "model"}
                        >
                          {cell + sep}
                        </Text>
                      );
                    })}
                  </Box>
                );
              })}
            </>
          )}
        </Box>
        <ScrollRail totalRows={filtered.length} viewportRows={maxRows} scrollTop={scrollTop} />
      </Box>

      <Box marginTop={1} justifyContent="flex-end" gap={2} flexWrap="wrap">
        <AppButton label="Enter Select" variant="primary" disabled={filtered.length === 0} />
        <AppButton label="Ctrl+R Refresh" variant="secondary" />
        <AppButton label="Esc Cancel" variant="secondary" />
      </Box>
      <AlertBlock message={alert} severity="info" />
    </Box>
  );
}
