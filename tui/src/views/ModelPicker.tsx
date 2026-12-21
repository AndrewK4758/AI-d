import { Box, Text, useInput } from "ink";
import React, { useEffect, useState } from "react";
import type { ProxyModelInfo } from "../client/uds-client.js";
import { Badge, Divider, formatCtx, padCol, palette } from "./theme.js";

export interface ModelPickerProps {
  models: ProxyModelInfo[];
  activeModel: string;
  isActive: boolean;
  onSelect: (modelId: string) => void;
  onRefresh: () => void;
  onClose: () => void;
}

interface PickerEntry {
  id: string;
  label: string;
  loaded?: boolean;
  contextWindow?: number;
  vision?: boolean;
  tools?: boolean;
  embedding?: boolean;
}

export function ModelPicker({
  models,
  activeModel,
  isActive,
  onSelect,
  onRefresh,
  onClose,
}: ModelPickerProps): React.ReactElement {
  const entries: PickerEntry[] = [
    { id: "", label: "default (config route)" },
    ...models.map((m) => ({
      id: m.id,
      label: m.id,
      loaded: m.loaded,
      contextWindow: m.contextWindow,
      vision: m.vision,
      tools: m.tools,
      embedding: m.embedding,
    })),
  ];

  const [selectedIdx, setSelectedIdx] = useState(() => {
    const idx = entries.findIndex((e) => e.id === activeModel);
    return idx >= 0 ? idx : 0;
  });

  useEffect(() => {
    if (selectedIdx >= entries.length) {
      setSelectedIdx(Math.max(0, entries.length - 1));
    }
  }, [entries.length, selectedIdx]);

  useInput(
    (input, key) => {
      if (!isActive) return;
      if (key.escape) {
        onClose();
      } else if (input === "j" || key.downArrow) {
        setSelectedIdx((i) => Math.min(entries.length - 1, i + 1));
      } else if (input === "k" || key.upArrow) {
        setSelectedIdx((i) => Math.max(0, i - 1));
      } else if (key.return) {
        const picked = entries[selectedIdx];
        if (picked) {
          onSelect(picked.id);
        }
        onClose();
      } else if (input === "r") {
        onRefresh();
      }
    },
    { isActive },
  );

  return (
    <Box
      flexDirection="column"
      borderStyle="round"
      borderColor={palette.accent}
      paddingX={2}
      paddingY={1}
    >
      <Box justifyContent="space-between">
        <Text bold color={palette.accent}>
          ⚡ Select Model
        </Text>
        <Text color={palette.muted}>
          {models.length} discovered on proxy
        </Text>
      </Box>
      <Divider width={64} />

      <Box flexDirection="column" marginTop={1}>
        {entries.map((entry, idx) => {
          const selected = idx === selectedIdx;
          const isCurrent = entry.id === activeModel;
          const dot = entry.id === "" ? "◆" : entry.loaded ? "●" : "○";
          const dotColor = entry.id === "" ? palette.accent : entry.loaded ? palette.emerald : palette.muted;
          const ctx = formatCtx(entry.contextWindow);
          return (
            <Box key={entry.id || "__default__"} gap={1}>
              <Text color={selected ? palette.accent : palette.muted} bold={selected}>
                {selected ? "▸" : " "}
              </Text>
              <Text color={dotColor}>{dot}</Text>
              <Text
                color={selected ? palette.text : palette.subtext}
                backgroundColor={selected ? palette.activeBg : undefined}
                bold={selected || isCurrent}
              >
                {padCol(entry.label, 24)}
              </Text>
              {ctx ? <Badge label={ctx} color={palette.accent} bg={palette.pillBg} /> : <Text>{"      "}</Text>}
              {entry.tools && <Badge label="tools" color={palette.emerald} bg={palette.pillBg} />}
              {entry.vision && <Badge label="vision" color={palette.violet} bg={palette.pillBg} />}
              {entry.embedding && <Badge label="embed" color={palette.amber} bg={palette.pillBg} />}
              {isCurrent && <Text color={palette.emerald} bold>✓ active</Text>}
            </Box>
          );
        })}
        {models.length === 0 && (
          <Text color={palette.amber}>
            No live models returned from proxy yet. Press [r] to retry or type /model &lt;name&gt;.
          </Text>
        )}
      </Box>

      <Box marginTop={1}>
        <Text color={palette.muted}>
          [↑/↓ or j/k] move  [Enter] select  [r] refresh /v1/models  [Esc] close
        </Text>
      </Box>
    </Box>
  );
}
