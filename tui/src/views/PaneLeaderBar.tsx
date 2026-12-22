import { Box, Text, useInput } from "ink";
import React from "react";
import { Badge, useTheme } from "./theme.js";

export type PaneAction =
  | { type: "split_right" }
  | { type: "split_down" }
  | { type: "focus"; dx: number; dy: number }
  | { type: "resize"; dx: number; dy: number }
  | { type: "swap" }
  | { type: "rotate" }
  | { type: "equalize" }
  | { type: "zoom" }
  | { type: "detach" }
  | { type: "close" }
  | { type: "new_tab" }
  | { type: "dup_tab" }
  | { type: "cycle_tab"; step: number }
  | { type: "select_tab"; index: number }
  | { type: "cycle_view" }
  | { type: "cockpit" }
  | { type: "save_layout" }
  | { type: "toggle_theme" }
  | { type: "cancel" };

export interface PaneLeaderBarProps {
  isActive: boolean;
  onAction: (action: PaneAction) => void;
}

export function PaneLeaderBar({ isActive, onAction }: PaneLeaderBarProps): React.ReactElement {
  const th = useTheme();

  useInput(
    (input, key) => {
      if (!isActive) return;
      if (key.escape || input === "q") {
        onAction({ type: "cancel" });
      } else if (input === "|" || input === "o") {
        onAction({ type: "split_right" });
      } else if (input === "-" || input === "e") {
        onAction({ type: "split_down" });
      } else if (input === "h" || key.leftArrow) {
        onAction({ type: "focus", dx: -1, dy: 0 });
      } else if (input === "l" || key.rightArrow) {
        onAction({ type: "focus", dx: 1, dy: 0 });
      } else if (input === "k" || key.upArrow) {
        onAction({ type: "focus", dx: 0, dy: -1 });
      } else if (input === "j" || key.downArrow) {
        onAction({ type: "focus", dx: 0, dy: 1 });
      } else if (input === "H") {
        onAction({ type: "resize", dx: -1, dy: 0 });
      } else if (input === "L") {
        onAction({ type: "resize", dx: 1, dy: 0 });
      } else if (input === "K") {
        onAction({ type: "resize", dx: 0, dy: -1 });
      } else if (input === "J") {
        onAction({ type: "resize", dx: 0, dy: 1 });
      } else if (input === "s") {
        onAction({ type: "swap" });
      } else if (input === "r") {
        onAction({ type: "rotate" });
      } else if (input === "=") {
        onAction({ type: "equalize" });
      } else if (input === "z") {
        onAction({ type: "zoom" });
      } else if (input === "d") {
        onAction({ type: "detach" });
      } else if (input === "x") {
        onAction({ type: "close" });
      } else if (input === "t") {
        onAction({ type: "new_tab" });
      } else if (input === "D") {
        onAction({ type: "dup_tab" });
      } else if (input === "]") {
        onAction({ type: "cycle_tab", step: 1 });
      } else if (input === "[") {
        onAction({ type: "cycle_tab", step: -1 });
      } else if (input >= "1" && input <= "9") {
        onAction({ type: "select_tab", index: Number(input) - 1 });
      } else if (input === "v") {
        onAction({ type: "cycle_view" });
      } else if (input === "c") {
        onAction({ type: "cockpit" });
      } else if (input === "w") {
        onAction({ type: "save_layout" });
      } else if (input === "T") {
        onAction({ type: "toggle_theme" });
      } else {
        onAction({ type: "cancel" });
      }
    },
    { isActive },
  );

  return (
    <Box gap={1} flexWrap="wrap">
      <Badge label="PANE/TAB" color={th.text} bg={th.activeBg} bold />
      <Text color={th.subtext}>
        <Text color={th.gold}>|/-</Text> split{"  "}
        <Text color={th.gold}>hjkl</Text> focus{"  "}
        <Text color={th.gold}>HJKL</Text> resize{"  "}
        <Text color={th.gold}>s</Text> swap{"  "}
        <Text color={th.gold}>r</Text> rotate{"  "}
        <Text color={th.gold}>=</Text> equal{"  "}
        <Text color={th.gold}>z</Text> zoom{"  "}
        <Text color={th.gold}>d</Text> detach{"  "}
        <Text color={th.gold}>x</Text> close{"  "}
        <Text color={th.accent}>t/D</Text> tab{"  "}
        <Text color={th.accent}>[/]/1-9</Text> switch{"  "}
        <Text color={th.teal}>v</Text> view{"  "}
        <Text color={th.teal}>c</Text> cockpit{"  "}
        <Text color={th.emerald}>w</Text> save{"  "}
        <Text color={th.amber}>T</Text> theme{"  "}
        <Text color={th.muted}>Esc</Text>
      </Text>
    </Box>
  );
}
