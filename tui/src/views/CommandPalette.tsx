import { Box, Text, useInput } from "ink";
import React, { useEffect, useMemo, useRef, useState } from "react";
import { layoutColumns, type ColumnDef } from "./columns.js";
import { filterAndRank } from "./listFilter.js";
import { isMouseSequence, stripMouseSequences, type TaggedMouseEvent } from "./mouse.js";
import { useTheme } from "./theme.js";
import { AppButton, PaintedInput, ScrollRail } from "./ui.js";

export interface PaletteCommand {
  id: string;
  label: string;
  keys: string;
}

export interface CommandPaletteProps {
  commands: PaletteCommand[];
  maxWidth?: number;
  maxHeight?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  onRun: (commandId: string) => void;
  onClose: () => void;
}

export function CommandPalette({
  commands,
  maxWidth = 80,
  maxHeight = 26,
  mouseEvent = null,
  isActive,
  onRun,
  onClose,
}: CommandPaletteProps): React.ReactElement {
  const th = useTheme();
  const [query, setQuery] = useState("");
  const [cursor, setCursor] = useState(0);
  const [selectedIdx, setSelectedIdx] = useState(0);
  const lastMouseSeqRef = useRef(-1);

  const boxWidth = Math.max(36, Math.min(66, maxWidth - 4));
  const maxRows = Math.max(3, Math.min(9, maxHeight - 10));

  const filtered = useMemo(
    () => filterAndRank(commands, query, (c) => `${c.label} ${c.keys}`),
    [commands, query],
  );

  useEffect(() => {
    setSelectedIdx(0);
  }, [query]);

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

  const columns: ColumnDef<PaletteCommand>[] = useMemo(
    () => [
      { id: "command", header: "COMMAND", kind: "name", minWidth: 16, maxWidth: 42, value: (c) => c.label },
      { id: "keys", header: "KEYS", kind: "key", value: (c) => c.keys },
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
      if (key.return) {
        const picked = filtered[clampedIdx];
        if (picked) {
          onClose();
          onRun(picked.id);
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
        }
        return;
      }
      if (input && !key.ctrl && !key.meta) {
        const clean = stripMouseSequences(input).replace(/\r|\n/g, "");
        if (clean) {
          setQuery((q) => q.slice(0, cursor) + clean + q.slice(cursor));
          setCursor((c) => c + clean.length);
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
      <Text bold color={th.text}>
        Commands
      </Text>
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
              {page.map((cmd, localIdx) => {
                const isSel = scrollTop + localIdx === clampedIdx;
                const cells = table.formatRowCells(cmd);
                const rowBg = isSel ? th.activeBg : undefined;
                return (
                  <Box key={cmd.id}>
                    <Text color={isSel ? th.text : th.subtext} backgroundColor={rowBg} bold={isSel}>
                      {cells[0] ?? ""}
                    </Text>
                    {cells.length > 1 && (
                      <Text color={th.readOnly} backgroundColor={rowBg}>
                        {table.separator + (cells[1] ?? "")}
                      </Text>
                    )}
                  </Box>
                );
              })}
            </>
          )}
        </Box>
        <ScrollRail totalRows={filtered.length} viewportRows={maxRows} scrollTop={scrollTop} />
      </Box>

      <Box marginTop={1} justifyContent="flex-end" gap={2} flexWrap="wrap">
        <AppButton label="Enter Run" variant="primary" disabled={filtered.length === 0} />
        <AppButton label="Esc Cancel" variant="secondary" />
      </Box>
    </Box>
  );
}
