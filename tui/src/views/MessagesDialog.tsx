import { Box, Text, useInput } from "ink";
import React, { useEffect, useRef, useState } from "react";
import { isMouseSequence, type TaggedMouseEvent } from "./mouse.js";
import type { StatusMessageEntry } from "./statusLog.js";
import { wrapText } from "./textFormat.js";
import { truncateText, useTheme } from "./theme.js";
import { formatLocalAt } from "./times.js";
import { AppButton, ScrollRail } from "./ui.js";

export interface MessagesDialogProps {
  entries: StatusMessageEntry[];
  maxWidth?: number;
  maxHeight?: number;
  mouseEvent?: TaggedMouseEvent | null;
  isActive: boolean;
  onClose: () => void;
}

export function MessagesDialog({
  entries,
  maxWidth = 80,
  maxHeight = 26,
  mouseEvent = null,
  isActive,
  onClose,
}: MessagesDialogProps): React.ReactElement {
  const th = useTheme();
  const [selectedIdx, setSelectedIdx] = useState(0);
  const lastMouseSeqRef = useRef(-1);
  const boxWidth = Math.max(36, Math.min(78, maxWidth - 4));
  const maxRows = Math.max(3, Math.min(10, maxHeight - 9));

  useEffect(() => {
    if (!isActive || !mouseEvent || mouseEvent.seq === lastMouseSeqRef.current) return;
    lastMouseSeqRef.current = mouseEvent.seq;
    const ev = mouseEvent.event;
    if (ev.kind === "wheel_up" && entries.length > 0) {
      setSelectedIdx((i) => Math.max(0, i - 1));
    } else if (ev.kind === "wheel_down" && entries.length > 0) {
      setSelectedIdx((i) => Math.min(entries.length - 1, i + 1));
    }
  }, [isActive, mouseEvent, entries.length]);

  const clampedIdx = entries.length === 0 ? 0 : Math.min(selectedIdx, entries.length - 1);
  const selectedEntry = entries[clampedIdx] ?? null;
  const msgBudget = Math.max(10, boxWidth - 22);
  const scrollTop = Math.max(0, Math.min(entries.length - maxRows, clampedIdx - Math.floor(maxRows / 2)));
  const page = entries.slice(scrollTop, scrollTop + maxRows);
  const nowMs = Date.now();

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;
      if (key.escape) {
        onClose();
        return;
      }
      if ((input === "j" || key.downArrow) && entries.length > 0) {
        setSelectedIdx((i) => Math.min(entries.length - 1, i + 1));
      } else if ((input === "k" || key.upArrow) && entries.length > 0) {
        setSelectedIdx((i) => Math.max(0, i - 1));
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
        Messages
      </Text>

      <Box marginTop={1} flexDirection="row">
        <Box flexDirection="column" flexGrow={1}>
          {entries.length === 0 ? (
            <Box minHeight={4} justifyContent="center" alignItems="center">
              <Text color={th.readOnly}>No messages yet</Text>
            </Box>
          ) : (
            page.map((entry, localIdx) => {
              const isSel = scrollTop + localIdx === clampedIdx;
              const rowBg = isSel ? th.activeBg : undefined;
              const when = formatLocalAt(entry.atMs, nowMs).padEnd(12, " ");
              return (
                <Text
                  key={entry.id}
                  backgroundColor={rowBg}
                  color={entry.severity === "error" ? th.error : isSel ? th.text : th.subtext}
                  bold={isSel}
                >
                  <Text color={th.readOnly} backgroundColor={rowBg}>
                    {when}
                  </Text>
                  {"  "}
                  {truncateText(entry.text, msgBudget)}
                </Text>
              );
            })
          )}
        </Box>
        <ScrollRail totalRows={entries.length} viewportRows={maxRows} scrollTop={scrollTop} />
      </Box>

      {selectedEntry && selectedEntry.text.length > msgBudget && (
        <Box
          marginTop={1}
          flexDirection="column"
          borderStyle="single"
          borderTop
          borderBottom={false}
          borderLeft={false}
          borderRight={false}
          borderColor={th.border}
          paddingTop={0}
        >
          {wrapText(selectedEntry.text, Math.max(16, boxWidth - 6))
            .slice(0, 3)
            .map((ln, idx) => (
              <Text
                key={`msg-prev-${idx}`}
                color={selectedEntry.severity === "error" ? th.error : th.subtext}
              >
                {ln}
              </Text>
            ))}
        </Box>
      )}

      <Box marginTop={1} justifyContent="flex-end">
        <AppButton label="Esc Close" variant="secondary" />
      </Box>
    </Box>
  );
}
