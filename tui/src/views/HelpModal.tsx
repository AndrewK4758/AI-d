import { Box, Text, useInput } from "ink";
import React from "react";
import { isMouseSequence } from "./mouse.js";
import { useTheme } from "./theme.js";
import { AppButton } from "./ui.js";

export interface HelpModalProps {
  areaTitle: string;
  areaEntries: Array<[string, string]>;
  globalEntries?: Array<[string, string]>;
  dialogMode?: boolean;
  maxWidth?: number;
  isActive: boolean;
  onClose: () => void;
}

function padKey(s: string, w: number): string {
  return s.length >= w ? `${s} ` : s + " ".repeat(w - s.length);
}

export function HelpModal({
  areaTitle,
  areaEntries,
  globalEntries = [],
  dialogMode = false,
  maxWidth = 92,
  isActive,
  onClose,
}: HelpModalProps): React.ReactElement {
  const th = useTheme();
  const stacked = dialogMode || maxWidth < 88;
  const boxWidth = Math.max(36, Math.min(maxWidth - 4, stacked ? 64 : 88));

  useInput(
    (input, key) => {
      if (!isActive || isMouseSequence(input)) return;
      if (key.escape || input === "?") {
        onClose();
      }
    },
    { isActive },
  );

  const renderColumn = (heading: string, rows: Array<[string, string]>) => (
    <Box flexDirection="column" flexGrow={1}>
      <Text bold color={th.text}>
        {heading}
      </Text>
      <Box flexDirection="column" marginTop={1}>
        {rows.map(([k, desc]) => (
          <Text key={`${heading}-${k}-${desc}`}>
            <Text color={th.gold}>{padKey(k, 16)}</Text>
            <Text color={th.subtext}>{desc}</Text>
          </Text>
        ))}
      </Box>
    </Box>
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
        {dialogMode ? `${areaTitle} — Keys` : "Antigravity Shortcuts & Mouse"}
      </Text>

      <Box
        marginTop={1}
        flexDirection={stacked ? "column" : "row"}
        gap={stacked ? 1 : 3}
      >
        {dialogMode ? (
          renderColumn(areaTitle, areaEntries)
        ) : stacked ? (
          <>
            {renderColumn(areaTitle, areaEntries)}
            {globalEntries.length > 0 && renderColumn("Everywhere", globalEntries)}
          </>
        ) : (
          <>
            {globalEntries.length > 0 && renderColumn("Everywhere", globalEntries)}
            {renderColumn(areaTitle, areaEntries)}
          </>
        )}
      </Box>

      <Box marginTop={1} justifyContent="flex-end">
        <AppButton label="Esc Close" variant="secondary" />
      </Box>
    </Box>
  );
}
