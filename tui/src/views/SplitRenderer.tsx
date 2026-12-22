import { Box, Text } from "ink";
import React from "react";
import { findLeaf, listLeaves, type LayoutNode, type PaneLeaf, type WorkspaceTab } from "./layoutTree.js";
import { useTheme } from "./theme.js";

export interface SplitRendererProps {
  tab: WorkspaceTab;
  width: number;
  height: number;
  renderLeaf: (leaf: PaneLeaf, opts: { focused: boolean; width: number; height: number; multiPane: boolean }) => React.ReactElement;
}

export function SplitRenderer({
  tab,
  width,
  height,
  renderLeaf,
}: SplitRendererProps): React.ReactElement {
  const th = useTheme();
  const leaves = listLeaves(tab.root);
  const multiPane = leaves.length > 1 && !tab.zoomed;

  if (tab.zoomed) {
    const activeLeaf = findLeaf(tab.root, tab.activePaneId) ?? leaves[0]!;
    return renderLeaf(activeLeaf, {
      focused: true,
      width,
      height,
      multiPane: false,
    });
  }

  const renderNode = (node: LayoutNode, w: number, h: number): React.ReactElement => {
    if (node.kind === "leaf") {
      const focused = node.id === tab.activePaneId;
      const bodyH = multiPane ? Math.max(4, h - 1) : h;
      const viewLabel = node.view === "agent" ? "Agent" : node.view === "proxy" ? "Proxy" : "Eval";
      return (
        <Box key={node.id} flexDirection="column" width={w}>
          {multiPane && (
            <Box justifyContent="space-between" width={w}>
              <Text bold={focused} color={focused ? th.gold : th.muted}>
                {focused ? "▸ " : "  "}
                {node.label || viewLabel} <Text color={th.muted}>({node.id})</Text>
              </Text>
              <Text color={focused ? th.accent : th.border}>
                {focused ? "● focused" : "○"}
              </Text>
            </Box>
          )}
          {renderLeaf(node, { focused, width: w, height: bodyH, multiPane })}
        </Box>
      );
    }

    if (node.orientation === "horizontal") {
      const usable = Math.max(2, w - 1);
      const w1 = Math.max(12, Math.min(usable - 12, Math.round(usable * node.ratio)));
      const w2 = Math.max(12, usable - w1);
      return (
        <Box key={node.id} flexDirection="row" width={w}>
          {renderNode(node.first, w1, h)}
          <Box width={1} flexDirection="column">
            {Array.from({ length: Math.max(4, Math.min(h, 40)) }).map((_, idx) => (
              <Text key={idx} color={th.border}>│</Text>
            ))}
          </Box>
          {renderNode(node.second, w2, h)}
        </Box>
      );
    }

    const usable = Math.max(4, h - 1);
    const h1 = Math.max(3, Math.min(usable - 3, Math.round(usable * node.ratio)));
    const h2 = Math.max(3, usable - h1);
    return (
      <Box key={node.id} flexDirection="column" width={w}>
        {renderNode(node.first, w, h1)}
        <Text color={th.border}>{"─".repeat(Math.max(8, w))}</Text>
        {renderNode(node.second, w, h2)}
      </Box>
    );
  };

  return renderNode(tab.root, width, height);
}
