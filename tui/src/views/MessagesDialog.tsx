import { Box, Text, useInput } from "ink";
import React, { useState } from "react";
import type { StatusMessageEntry } from "./statusLog.js";
import { useTheme } from "./theme.js";
import { formatLocalAt } from "./times.js";
import { AppButton, ScrollRail } from "./ui.js";

export interface MessagesDialogProps {
  entries: StatusMessageEntry[];
  isActive: boolean;
  onClose: () => void;
}

export function MessagesDialog({
  entries,
  isActive,
  onClose,
}: MessagesDialogProps): React.ReactElement {
  const th = useTheme();
  const [selectedIdx, setSelectedIdx] = useState(0);
  const maxRows = 10;
  const clampedIdx = entries.length === 0 ? 0 : Math.min(selectedIdx, entries.length - 1);
  const scrollTop = Math.max(0, Math.min(entries.length - maxRows, clampedIdx - Math.floor(maxRows / 2)));
  const page = entries.slice(scrollTop, scrollTop + maxRows);
  const nowMs = Date.now();

  useInput(
    (input, key) => {
      if (!isActive) return;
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
      width={78}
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
                  {entry.text}
                </Text>
              );
            })
          )}
        </Box>
        <ScrollRail totalRows={entries.length} viewportRows={maxRows} scrollTop={scrollTop} />
      </Box>

      <Box marginTop={1} justifyContent="flex-end">
        <AppButton label="Esc Close" variant="secondary" />
      </Box>
    </Box>
  );
}
