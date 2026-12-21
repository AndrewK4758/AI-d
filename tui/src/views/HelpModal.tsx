import { Box, Text, useInput } from "ink";
import React from "react";
import { Divider, padCol, palette } from "./theme.js";

export interface HelpModalProps {
  proxyListen: string;
  isActive: boolean;
  onClose: () => void;
}

const KEYBINDS: Array<[string, string]> = [
  ["Tab / Shift+Tab", "Cycle Agent, Proxy, and Eval views"],
  ["1 / 2 / 3", "Jump to view (nav mode or Proxy/Eval tabs)"],
  ["Ctrl+M", "Open live llama-swap Model Picker"],
  ["Ctrl+T", "Toggle collapsible Thinking block"],
  ["Ctrl+N", "Start a fresh Agent session"],
  ["↑ / ↓ (in prompt)", "Browse submitted prompt history"],
  ["← / → / Ctrl+A/E", "Move cursor inside prompt"],
  ["Ctrl+U / Ctrl+W", "Clear prompt line / delete previous word"],
  ["PgUp / PgDn", "Scroll transcript history"],
  ["Esc", "Cancel active run, or blur prompt to nav mode"],
  ["Ctrl+C", "Clear draft, cancel active run, or detach"],
  ["?", "Toggle this help overlay"],
];

const COMMANDS: Array<[string, string]> = [
  ["/model <name>", "Switch active model (or /model default)"],
  ["/models", "Open live Model Picker overlay"],
  ["/new", "Start a fresh session"],
  ["/clear", "Clear visible transcript"],
  ["/proxy", "Switch to Proxy Inspector tab"],
  ["/eval", "Switch to Eval Runner tab"],
  ["/help", "Open this help overlay"],
  ["/quit", "Detach TUI (daemon keeps running)"],
];

export function HelpModal({
  proxyListen,
  isActive,
  onClose,
}: HelpModalProps): React.ReactElement {
  useInput(
    (input, key) => {
      if (!isActive) return;
      if (key.escape || key.return || input === "?" || input === "q") {
        onClose();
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
          ? Keyboard Shortcuts &amp; Commands
        </Text>
        <Text color={palette.muted}>Proxy: http://{proxyListen}</Text>
      </Box>
      <Divider width={68} />

      <Box marginTop={1} gap={3}>
        <Box flexDirection="column">
          <Text bold color={palette.text}>
            Navigation &amp; Agent
          </Text>
          {KEYBINDS.map(([k, desc]) => (
            <Text key={k}>
              <Text color={palette.accent}>{padCol(k, 19)}</Text>
              <Text color={palette.subtext}>{desc}</Text>
            </Text>
          ))}
        </Box>

        <Box flexDirection="column">
          <Text bold color={palette.text}>
            Slash Commands
          </Text>
          {COMMANDS.map(([cmd, desc]) => (
            <Text key={cmd}>
              <Text color={palette.emerald}>{padCol(cmd, 15)}</Text>
              <Text color={palette.subtext}>{desc}</Text>
            </Text>
          ))}
        </Box>
      </Box>

      <Box marginTop={1}>
        <Text color={palette.muted}>Press [Esc], [Enter], [?], or [q] to close</Text>
      </Box>
    </Box>
  );
}
