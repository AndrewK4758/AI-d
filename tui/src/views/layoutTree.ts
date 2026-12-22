export type PaneView = "agent" | "proxy" | "eval";
export type SplitOrientation = "horizontal" | "vertical";
export type LayoutPreset = "single" | "cockpit" | "dual-agent" | "trio";

export interface PaneLeaf {
  kind: "leaf";
  id: string;
  view: PaneView;
  label?: string;
}

export interface SplitBranch {
  kind: "split";
  id: string;
  orientation: SplitOrientation; // horizontal = left|right, vertical = top/bottom
  ratio: number; // fraction [0.2, 0.8] assigned to first child
  first: LayoutNode;
  second: LayoutNode;
}

export type LayoutNode = PaneLeaf | SplitBranch;

export interface WorkspaceTab {
  id: string;
  title: string;
  customTitle?: string;
  root: LayoutNode;
  activePaneId: string;
  mruPaneIds: string[];
  zoomed: boolean;
}

export interface WorkspaceLayout {
  tabs: WorkspaceTab[];
  activeTabId: string;
  nextId: number;
}

export interface PaneRect {
  paneId: string;
  x: number;
  y: number;
  w: number;
  h: number;
}

function clampRatio(r: number): number {
  return Math.max(0.2, Math.min(0.8, r));
}

function allocId(layout: WorkspaceLayout, prefix: string): [string, WorkspaceLayout] {
  const id = `${prefix}_${layout.nextId}`;
  return [id, { ...layout, nextId: layout.nextId + 1 }];
}

export function listLeaves(node: LayoutNode): PaneLeaf[] {
  if (node.kind === "leaf") return [node];
  return [...listLeaves(node.first), ...listLeaves(node.second)];
}

export function findLeaf(node: LayoutNode, paneId: string): PaneLeaf | null {
  if (node.kind === "leaf") return node.id === paneId ? node : null;
  return findLeaf(node.first, paneId) ?? findLeaf(node.second, paneId);
}

export function getActiveTab(layout: WorkspaceLayout): WorkspaceTab {
  return layout.tabs.find((t) => t.id === layout.activeTabId) ?? layout.tabs[0]!;
}

export function defaultTabTitle(tab: WorkspaceTab): string {
  if (tab.customTitle) return tab.customTitle;
  const leaves = listLeaves(tab.root);
  if (leaves.length === 1) {
    const v = leaves[0]!.view;
    return v === "agent" ? "Agent" : v === "proxy" ? "Proxy" : "Eval";
  }
  const hasAgent = leaves.some((l) => l.view === "agent");
  const hasProxy = leaves.some((l) => l.view === "proxy");
  if (hasAgent && hasProxy && leaves.length === 2) return "Cockpit";
  return `${tab.title} [${leaves.length}]`;
}

export function createDefaultLayout(): WorkspaceLayout {
  return createPresetLayout("single");
}

export function createPresetLayout(preset: LayoutPreset): WorkspaceLayout {
  const leaf1: PaneLeaf = { kind: "leaf", id: "pane_1", view: "agent" };
  if (preset === "single") {
    return {
      tabs: [
        {
          id: "tab_1",
          title: "Agent",
          root: leaf1,
          activePaneId: "pane_1",
          mruPaneIds: ["pane_1"],
          zoomed: false,
        },
        {
          id: "tab_2",
          title: "Proxy",
          root: { kind: "leaf", id: "pane_2", view: "proxy" },
          activePaneId: "pane_2",
          mruPaneIds: ["pane_2"],
          zoomed: false,
        },
        {
          id: "tab_3",
          title: "Eval",
          root: { kind: "leaf", id: "pane_3", view: "eval" },
          activePaneId: "pane_3",
          mruPaneIds: ["pane_3"],
          zoomed: false,
        },
      ],
      activeTabId: "tab_1",
      nextId: 4,
    };
  }
  if (preset === "cockpit") {
    return {
      tabs: [
        {
          id: "tab_1",
          title: "Cockpit",
          root: {
            kind: "split",
            id: "split_1",
            orientation: "horizontal",
            ratio: 0.62,
            first: leaf1,
            second: { kind: "leaf", id: "pane_2", view: "proxy" },
          },
          activePaneId: "pane_1",
          mruPaneIds: ["pane_1", "pane_2"],
          zoomed: false,
        },
        {
          id: "tab_2",
          title: "Eval",
          root: { kind: "leaf", id: "pane_3", view: "eval" },
          activePaneId: "pane_3",
          mruPaneIds: ["pane_3"],
          zoomed: false,
        },
      ],
      activeTabId: "tab_1",
      nextId: 4,
    };
  }
  if (preset === "dual-agent") {
    return {
      tabs: [
        {
          id: "tab_1",
          title: "Dual",
          root: {
            kind: "split",
            id: "split_1",
            orientation: "horizontal",
            ratio: 0.5,
            first: leaf1,
            second: { kind: "leaf", id: "pane_2", view: "agent" },
          },
          activePaneId: "pane_1",
          mruPaneIds: ["pane_1", "pane_2"],
          zoomed: false,
        },
      ],
      activeTabId: "tab_1",
      nextId: 3,
    };
  }
  // trio: Agent | (Proxy / Eval)
  return {
    tabs: [
      {
        id: "tab_1",
        title: "Trio",
        root: {
          kind: "split",
          id: "split_1",
          orientation: "horizontal",
          ratio: 0.58,
          first: leaf1,
          second: {
            kind: "split",
            id: "split_2",
            orientation: "vertical",
            ratio: 0.55,
            first: { kind: "leaf", id: "pane_2", view: "proxy" },
            second: { kind: "leaf", id: "pane_3", view: "eval" },
          },
        },
        activePaneId: "pane_1",
        mruPaneIds: ["pane_1", "pane_2", "pane_3"],
        zoomed: false,
      },
    ],
    activeTabId: "tab_1",
    nextId: 4,
  };
}

export function computeLeafRects(node: LayoutNode, width: number, height: number, x = 0, y = 0): PaneRect[] {
  if (node.kind === "leaf") {
    return [{ paneId: node.id, x, y, w: Math.max(1, width), h: Math.max(1, height) }];
  }
  if (node.orientation === "horizontal") {
    const usable = Math.max(2, width - 1); // 1 col divider
    const w1 = Math.max(1, Math.min(usable - 1, Math.round(usable * node.ratio)));
    const w2 = Math.max(1, usable - w1);
    return [
      ...computeLeafRects(node.first, w1, height, x, y),
      ...computeLeafRects(node.second, w2, height, x + w1 + 1, y),
    ];
  }
  const usable = Math.max(2, height - 1); // 1 row divider
  const h1 = Math.max(1, Math.min(usable - 1, Math.round(usable * node.ratio)));
  const h2 = Math.max(1, usable - h1);
  return [
    ...computeLeafRects(node.first, width, h1, x, y),
    ...computeLeafRects(node.second, width, h2, x, y + h1 + 1),
  ];
}

function updateActiveTab(layout: WorkspaceLayout, fn: (tab: WorkspaceTab) => WorkspaceTab): WorkspaceLayout {
  return {
    ...layout,
    tabs: layout.tabs.map((t) => (t.id === layout.activeTabId ? fn(t) : t)),
  };
}

function replaceNode(node: LayoutNode, targetId: string, replacement: LayoutNode): LayoutNode {
  if (node.kind === "leaf") {
    return node.id === targetId ? replacement : node;
  }
  return {
    ...node,
    first: replaceNode(node.first, targetId, replacement),
    second: replaceNode(node.second, targetId, replacement),
  };
}

function removeLeaf(node: LayoutNode, targetId: string): LayoutNode | null {
  if (node.kind === "leaf") {
    return node.id === targetId ? null : node;
  }
  const first = removeLeaf(node.first, targetId);
  const second = removeLeaf(node.second, targetId);
  if (!first) return second;
  if (!second) return first;
  return { ...node, first, second };
}

function touchMRU(tab: WorkspaceTab, paneId: string): WorkspaceTab {
  const nextMRU = [paneId, ...tab.mruPaneIds.filter((id) => id !== paneId)];
  return { ...tab, activePaneId: paneId, mruPaneIds: nextMRU };
}

export function splitPane(
  layout: WorkspaceLayout,
  paneId: string,
  orientation: SplitOrientation,
  newView: PaneView = "agent",
): WorkspaceLayout {
  const [newPaneId, l1] = allocId(layout, "pane");
  const [splitId, l2] = allocId(l1, "split");
  return updateActiveTab(l2, (tab) => {
    const target = findLeaf(tab.root, paneId);
    if (!target) return tab;
    const newLeaf: PaneLeaf = { kind: "leaf", id: newPaneId, view: newView };
    const branch: SplitBranch = {
      kind: "split",
      id: splitId,
      orientation,
      ratio: 0.5,
      first: target,
      second: newLeaf,
    };
    return touchMRU(
      { ...tab, root: replaceNode(tab.root, paneId, branch), zoomed: false },
      newPaneId,
    );
  });
}

export function closePane(layout: WorkspaceLayout, paneId: string): WorkspaceLayout {
  const active = getActiveTab(layout);
  const leaves = listLeaves(active.root);
  if (leaves.length <= 1) {
    return closeTab(layout, active.id);
  }
  return updateActiveTab(layout, (tab) => {
    const nextRoot = removeLeaf(tab.root, paneId);
    if (!nextRoot) return tab;
    const remaining = new Set(listLeaves(nextRoot).map((l) => l.id));
    const nextMRU = tab.mruPaneIds.filter((id) => remaining.has(id));
    const nextActive = nextMRU[0] ?? listLeaves(nextRoot)[0]!.id;
    return {
      ...tab,
      root: nextRoot,
      activePaneId: nextActive,
      mruPaneIds: [nextActive, ...nextMRU.filter((id) => id !== nextActive)],
      zoomed: remaining.size <= 1 ? false : tab.zoomed,
    };
  });
}

export function findDirectionalNeighbor(tab: WorkspaceTab, dx: number, dy: number): string | null {
  const rects = computeLeafRects(tab.root, 100, 40);
  const origin = rects.find((r) => r.paneId === tab.activePaneId);
  if (!origin) return null;
  const ocx = origin.x + origin.w / 2;
  const ocy = origin.y + origin.h / 2;

  let bestId: string | null = null;
  let bestScore = Infinity;
  for (const r of rects) {
    if (r.paneId === origin.paneId) continue;
    const rcx = r.x + r.w / 2;
    const rcy = r.y + r.h / 2;
    const vx = rcx - ocx;
    const vy = rcy - ocy;
    const primary = vx * dx + vy * dy;
    if (primary <= 0) continue;
    const perp = dx !== 0 ? Math.abs(vy) : Math.abs(vx);
    const score = primary + perp * 2.5;
    if (score < bestScore) {
      bestScore = score;
      bestId = r.paneId;
    }
  }
  return bestId;
}

export function focusDirection(layout: WorkspaceLayout, dx: number, dy: number): WorkspaceLayout {
  return updateActiveTab(layout, (tab) => {
    const neighbor = findDirectionalNeighbor(tab, dx, dy);
    if (!neighbor) return tab;
    return touchMRU({ ...tab, zoomed: false }, neighbor);
  });
}

export function focusPane(layout: WorkspaceLayout, paneId: string): WorkspaceLayout {
  return updateActiveTab(layout, (tab) => {
    if (!findLeaf(tab.root, paneId)) return tab;
    return touchMRU(tab, paneId);
  });
}

function resizeNode(
  node: LayoutNode,
  paneId: string,
  wantOrient: SplitOrientation,
  delta: number,
): { node: LayoutNode; adjusted: boolean } {
  if (node.kind === "leaf") return { node, adjusted: false };
  const inFirst = findLeaf(node.first, paneId) !== null;
  const inSecond = findLeaf(node.second, paneId) !== null;
  if (!inFirst && !inSecond) return { node, adjusted: false };

  const child = inFirst ? resizeNode(node.first, paneId, wantOrient, delta) : resizeNode(node.second, paneId, wantOrient, delta);
  if (child.adjusted) {
    return {
      node: inFirst ? { ...node, first: child.node } : { ...node, second: child.node },
      adjusted: true,
    };
  }
  if (node.orientation === wantOrient) {
    const signed = inFirst ? delta : -delta;
    return {
      node: { ...node, ratio: clampRatio(node.ratio + signed) },
      adjusted: true,
    };
  }
  return { node, adjusted: false };
}

export function resizePane(
  layout: WorkspaceLayout,
  paneId: string,
  dx: number,
  dy: number,
  step = 0.05,
): WorkspaceLayout {
  const wantOrient: SplitOrientation = dx !== 0 ? "horizontal" : "vertical";
  const dir = dx !== 0 ? dx : dy;
  return updateActiveTab(layout, (tab) => {
    const { node } = resizeNode(tab.root, paneId, wantOrient, dir * step);
    return { ...tab, root: node };
  });
}

function swapTwoLeaves(node: LayoutNode, a: PaneLeaf, b: PaneLeaf): LayoutNode {
  if (node.kind === "leaf") {
    if (node.id === a.id) return b;
    if (node.id === b.id) return a;
    return node;
  }
  return {
    ...node,
    first: swapTwoLeaves(node.first, a, b),
    second: swapTwoLeaves(node.second, a, b),
  };
}

export function swapPane(layout: WorkspaceLayout, paneId: string, dx: number, dy: number): WorkspaceLayout {
  return updateActiveTab(layout, (tab) => {
    let neighborId = findDirectionalNeighbor(tab, dx, dy);
    if (!neighborId) {
      const leaves = listLeaves(tab.root);
      if (leaves.length < 2) return tab;
      const idx = leaves.findIndex((l) => l.id === paneId);
      neighborId = leaves[(idx + 1) % leaves.length]!.id;
    }
    const a = findLeaf(tab.root, paneId);
    const b = findLeaf(tab.root, neighborId);
    if (!a || !b || a.id === b.id) return tab;
    return { ...tab, root: swapTwoLeaves(tab.root, a, b) };
  });
}

function rotateNearestBranch(node: LayoutNode, paneId: string): { node: LayoutNode; rotated: boolean } {
  if (node.kind === "leaf") return { node, rotated: false };
  const inFirst = findLeaf(node.first, paneId) !== null;
  const inSecond = findLeaf(node.second, paneId) !== null;
  if (!inFirst && !inSecond) return { node, rotated: false };
  const child = inFirst ? rotateNearestBranch(node.first, paneId) : rotateNearestBranch(node.second, paneId);
  if (child.rotated) {
    return {
      node: inFirst ? { ...node, first: child.node } : { ...node, second: child.node },
      rotated: true,
    };
  }
  return {
    node: { ...node, orientation: node.orientation === "horizontal" ? "vertical" : "horizontal" },
    rotated: true,
  };
}

export function rotateSplit(layout: WorkspaceLayout, paneId: string): WorkspaceLayout {
  return updateActiveTab(layout, (tab) => ({
    ...tab,
    root: rotateNearestBranch(tab.root, paneId).node,
  }));
}

function equalizeNode(node: LayoutNode): LayoutNode {
  if (node.kind === "leaf") return node;
  return {
    ...node,
    ratio: 0.5,
    first: equalizeNode(node.first),
    second: equalizeNode(node.second),
  };
}

export function equalizeSplits(layout: WorkspaceLayout): WorkspaceLayout {
  return updateActiveTab(layout, (tab) => ({ ...tab, root: equalizeNode(tab.root) }));
}

export function toggleZoom(layout: WorkspaceLayout): WorkspaceLayout {
  return updateActiveTab(layout, (tab) => {
    if (listLeaves(tab.root).length <= 1) return { ...tab, zoomed: false };
    return { ...tab, zoomed: !tab.zoomed };
  });
}

export function setPaneView(layout: WorkspaceLayout, paneId: string, view: PaneView): WorkspaceLayout {
  return updateActiveTab(layout, (tab) => {
    const leaf = findLeaf(tab.root, paneId);
    if (!leaf) return tab;
    return { ...tab, root: replaceNode(tab.root, paneId, { ...leaf, view }) };
  });
}

export function cyclePaneView(layout: WorkspaceLayout, paneId: string): WorkspaceLayout {
  const active = getActiveTab(layout);
  const leaf = findLeaf(active.root, paneId);
  if (!leaf) return layout;
  const order: PaneView[] = ["agent", "proxy", "eval"];
  const next = order[(order.indexOf(leaf.view) + 1) % order.length]!;
  return setPaneView(layout, paneId, next);
}

export function detachPaneToNewTab(layout: WorkspaceLayout, paneId: string): WorkspaceLayout {
  const active = getActiveTab(layout);
  const leaves = listLeaves(active.root);
  if (leaves.length <= 1) return layout;
  const leaf = findLeaf(active.root, paneId);
  if (!leaf) return layout;
  const nextRoot = removeLeaf(active.root, paneId);
  if (!nextRoot) return layout;

  const [newTabId, l1] = allocId(layout, "tab");
  const remaining = new Set(listLeaves(nextRoot).map((l) => l.id));
  const nextMRU = active.mruPaneIds.filter((id) => remaining.has(id));
  const nextActive = nextMRU[0] ?? listLeaves(nextRoot)[0]!.id;

  const title = leaf.view === "agent" ? "Agent" : leaf.view === "proxy" ? "Proxy" : "Eval";
  const detachedTab: WorkspaceTab = {
    id: newTabId,
    title,
    root: leaf,
    activePaneId: leaf.id,
    mruPaneIds: [leaf.id],
    zoomed: false,
  };
  const updatedTabs = l1.tabs.map((t) =>
    t.id === active.id
      ? {
          ...t,
          root: nextRoot,
          activePaneId: nextActive,
          mruPaneIds: [nextActive, ...nextMRU.filter((id) => id !== nextActive)],
          zoomed: false,
        }
      : t,
  );
  return {
    ...l1,
    tabs: [...updatedTabs, detachedTab],
    activeTabId: newTabId,
  };
}

export function newTab(layout: WorkspaceLayout, view: PaneView = "agent", title?: string): WorkspaceLayout {
  const [tabId, l1] = allocId(layout, "tab");
  const [paneId, l2] = allocId(l1, "pane");
  const label = title ?? (view === "agent" ? "Agent" : view === "proxy" ? "Proxy" : "Eval");
  const tab: WorkspaceTab = {
    id: tabId,
    title: label,
    customTitle: title,
    root: { kind: "leaf", id: paneId, view },
    activePaneId: paneId,
    mruPaneIds: [paneId],
    zoomed: false,
  };
  return {
    ...l2,
    tabs: [...l2.tabs, tab],
    activeTabId: tabId,
  };
}

function cloneNodeWithNewIds(node: LayoutNode, layout: WorkspaceLayout): [LayoutNode, WorkspaceLayout] {
  if (node.kind === "leaf") {
    const [paneId, l1] = allocId(layout, "pane");
    return [{ ...node, id: paneId }, l1];
  }
  const [splitId, l1] = allocId(layout, "split");
  const [first, l2] = cloneNodeWithNewIds(node.first, l1);
  const [second, l3] = cloneNodeWithNewIds(node.second, l2);
  return [{ ...node, id: splitId, first, second }, l3];
}

export function duplicateTab(layout: WorkspaceLayout, tabId = layout.activeTabId): WorkspaceLayout {
  const src = layout.tabs.find((t) => t.id === tabId);
  if (!src) return layout;
  const [newTabId, l1] = allocId(layout, "tab");
  const [clonedRoot, l2] = cloneNodeWithNewIds(src.root, l1);
  const clonedLeaves = listLeaves(clonedRoot);
  const firstId = clonedLeaves[0]!.id;
  const dup: WorkspaceTab = {
    id: newTabId,
    title: src.title,
    customTitle: src.customTitle ? `${src.customTitle} (copy)` : undefined,
    root: clonedRoot,
    activePaneId: firstId,
    mruPaneIds: clonedLeaves.map((l) => l.id),
    zoomed: false,
  };
  return {
    ...l2,
    tabs: [...l2.tabs, dup],
    activeTabId: newTabId,
  };
}

export function renameTab(layout: WorkspaceLayout, tabId: string, name: string): WorkspaceLayout {
  const trimmed = name.trim();
  return {
    ...layout,
    tabs: layout.tabs.map((t) =>
      t.id === tabId ? { ...t, customTitle: trimmed || undefined } : t,
    ),
  };
}

export function closeTab(layout: WorkspaceLayout, tabId = layout.activeTabId): WorkspaceLayout {
  if (layout.tabs.length <= 1) return layout;
  const idx = layout.tabs.findIndex((t) => t.id === tabId);
  if (idx < 0) return layout;
  const nextTabs = layout.tabs.filter((t) => t.id !== tabId);
  const nextActive = layout.activeTabId === tabId
    ? nextTabs[Math.max(0, idx - 1)]!.id
    : layout.activeTabId;
  return { ...layout, tabs: nextTabs, activeTabId: nextActive };
}

export function selectTabByIndex(layout: WorkspaceLayout, idx: number): WorkspaceLayout {
  if (idx < 0 || idx >= layout.tabs.length) return layout;
  return { ...layout, activeTabId: layout.tabs[idx]!.id };
}

export function cycleTab(layout: WorkspaceLayout, step: number): WorkspaceLayout {
  const idx = layout.tabs.findIndex((t) => t.id === layout.activeTabId);
  const nextIdx = (idx + step + layout.tabs.length) % layout.tabs.length;
  return { ...layout, activeTabId: layout.tabs[nextIdx]!.id };
}
