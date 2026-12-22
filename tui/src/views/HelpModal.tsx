import { Box, Text, useInput } from "ink";
import React from "react";
import { Divider, padCol, useTheme } from "./theme.js";

export interface HelpModalProps {
  proxyListen: string;
  isActive: boolean;
  onClose: () => void;
}

const KEYBINDS: Array<[string, string]> = [
  ["Ctrl+P", "Pane/Tab leader (ghostty-union splits & tabs)"],
  ["Tab / Shift+Tab", "Cycle tabs (when not autocompleting)"],
  ["Shift+Tab (Agent)", "Cycle autonomy: strict / auto-edit / plan"],
  ["Ctrl+G (Running)", "Cycle Enter mode: QUEUE / STEER / INTERRUPT"],
  ["Ctrl+S (Running)", "Send draft immediately as inject steer"],
  ["Ctrl+K", "Pop latest queued prompt back to composer"],
  ["Ctrl+O", "Toggle compact vs verbose tool timeline"],
  ["Ctrl+T", "Toggle collapsible Thinking block"],
  ["Ctrl+M", "Open live llama-swap Model Picker"],
  ["Ctrl+N", "Start a fresh session in active pane"],
  ["Esc", "Cancel active run, or blur prompt to nav"],
  ["PgUp / PgDn", "Scroll transcript history"],
];

const COMMANDS: Array<[string, string]> = [
  ["/steer <msg>", "Inject steering update into active run"],
  ["/now <msg>", "Interrupt current turn & redirect run"],
  ["/queue <msg>", "Explicitly enqueue follow-up run"],
  ["/pop", "Pop latest queued prompt into composer"],
  ["/clearqueue", "Clear all queued runs for this session"],
  ["/mode <prof>", "strict | auto-edit | plan"],
  ["/split <r|d>", "Split pane right or down"],
  ["/pane <cmd>", "zoom | close | swap | rotate | equal | detach"],
  ["/tab <cmd>", "new | dup | close | rename <name>"],
  ["/layout <cmd>", "save | single | cockpit | dual | trio"],
  ["/theme <id>", "solar-forge | ollie"],
  ["/model <name>", "Switch model (/models opens picker)"],
];

export function HelpModal({
  proxyListen,
  isActive,
  onClose,
}: HelpModalProps): React.ReactElement {
  const th = useTheme();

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
      borderColor={th.gold}
      paddingX={2}
      paddingY={1}
    >
      <Box justifyContent="space-between" flexWrap="wrap" gap={1}>
        <Text bold color={th.gold}>
          ? Shortcuts, Queue/Steer &amp; Pane Controls
        </Text>
        <Text color={th.muted}>Proxy: http://{proxyListen}</Text>
      </Box>
      <Divider width={76} />

      <Box marginTop={1} gap={3} flexWrap="wrap">
        <Box flexDirection="column">
          <Text bold color={th.text}>
            Agent, Queue &amp; Steering
          </Text>
          {KEYBINDS.map(([k, desc]) => (
            <Text key={k}>
              <Text color={th.gold}>{padCol(k, 19)}</Text>
              <Text color={th.subtext}>{desc}</Text>
            </Text>
          ))}
        </Box>

        <Box flexDirection="column">
          <Text bold color={th.text}>
            Slash Commands
          </Text>
          {COMMANDS.map(([cmd, desc]) => (
            <Text key={cmd}>
              <Text color={th.emerald}>{padCol(cmd, 15)}</Text>
              <Text color={th.subtext}>{desc}</Text>
            </Text>
          ))}
        </Box>
      </Box>

      <Box marginTop={1}>
        <Text color={th.muted}>
          Leader (Ctrl+P): <Text color={th.gold}>|/-</Text> split  <Text color={th.gold}>hjkl</Text> focus  <Text color={th.gold}>HJKL</Text> resize  <Text color={th.gold}>s/r/=/z/d/x</Text> layout  <Text color={th.accent}>t/D/[/]/1-9</Text> tabs  <Text color={th.teal}>v/c</Text> view  <Text color={th.emerald}>w</Text> save  <Text color={th.amber}>T</Text> theme
        </Text>
      </Box>
      <Box marginTop={1}>
        <Text color={th.muted}>Press [Esc], [Enter], [?], or [q] to close</Text>
      </Box>
    </Box>
  );
}
