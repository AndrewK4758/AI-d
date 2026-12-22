import os from "node:os";

export type ColumnKind = "name" | "path" | "text" | "number" | "age" | "key";

export interface ColumnDef<T> {
  id: string;
  header: string;
  kind: ColumnKind;
  minWidth?: number;
  maxWidth?: number;
  value: (row: T) => string;
}

export interface ComputedColumn<T> {
  def: ColumnDef<T>;
  width: number;
  align: "left" | "right";
}

export interface ColumnLayoutResult<T> {
  columns: ComputedColumn<T>[];
  headerLine: string;
  formatRowCells: (row: T) => string[];
  separator: string;
}

const GAP = "  ";

export function shortenHome(p: string): string {
  const home = os.homedir();
  if (!home) return p;
  if (p === home) return "~";
  if (p.startsWith(`${home}/`)) return `~${p.slice(home.length)}`;
  return p;
}

/**
 * Truncates a path from the start with "…", keeping the trailing folder/file segments.
 */
export function truncatePathStart(rawPath: string, maxWidth: number): string {
  const p = shortenHome(rawPath);
  if (maxWidth <= 0) return "";
  if (p.length <= maxWidth) return p;
  if (maxWidth === 1) return "…";
  return `…${p.slice(p.length - (maxWidth - 1))}`;
}

export function truncateEnd(text: string, maxWidth: number): string {
  const single = text.replace(/\s+/g, " ").trim();
  if (maxWidth <= 0) return "";
  if (single.length <= maxWidth) return single;
  return maxWidth === 1 ? "…" : `${single.slice(0, maxWidth - 1)}…`;
}

function isProtectedKind(kind: ColumnKind): boolean {
  return kind === "number" || kind === "age" || kind === "key";
}

function alignText(text: string, width: number, align: "left" | "right"): string {
  if (text.length >= width) return text.slice(0, width);
  const pad = " ".repeat(width - text.length);
  return align === "right" ? pad + text : text + pad;
}

function formatCellValue<T>(def: ColumnDef<T>, row: T, width: number): string {
  const raw = def.value(row);
  if (isProtectedKind(def.kind)) {
    return raw;
  }
  if (def.kind === "path") {
    return truncatePathStart(raw, width);
  }
  return truncateEnd(raw, width);
}

/**
 * Lays out tabular columns following MentalDesk rules:
 * - Two spaces between columns; last column does not stretch.
 * - Text/name/path/key align left; number/age align right (headers included).
 * - Overflow order: shrink name to minWidth, shrink path to minWidth,
 *   drop right-hand columns (rightmost first), drop left-hand columns
 *   (furthest first, keeping immediate left of name).
 * - Never truncates number, age, or key values — drops the column instead.
 */
export function layoutColumns<T>(
  defs: ColumnDef<T>[],
  rows: T[],
  availableWidth: number,
): ColumnLayoutResult<T> {
  if (defs.length === 0) {
    return {
      columns: [],
      headerLine: "",
      formatRowCells: () => [],
      separator: GAP,
    };
  }

  const natural = defs.map((def) => {
    let maxLen = def.header.length;
    for (const r of rows) {
      const val = def.kind === "path" ? shortenHome(def.value(r)) : def.value(r).replace(/\s+/g, " ").trim();
      if (val.length > maxLen) maxLen = val.length;
    }
    if (def.maxWidth && maxLen > def.maxWidth && !isProtectedKind(def.kind)) {
      maxLen = def.maxWidth;
    }
    const min = def.minWidth ?? (isProtectedKind(def.kind) ? maxLen : Math.min(maxLen, def.kind === "name" ? 12 : 10));
    return {
      def,
      width: maxLen,
      minWidth: Math.min(maxLen, Math.max(4, min)),
      align: (def.kind === "number" || def.kind === "age" ? "right" : "left") as "left" | "right",
    };
  });

  let active = natural.map((c) => ({ ...c }));
  const totalWidth = (cols: typeof active) =>
    cols.reduce((acc, c) => acc + c.width, 0) + Math.max(0, cols.length - 1) * GAP.length;

  // 1. Shrink name columns down to minWidth
  if (totalWidth(active) > availableWidth) {
    for (const c of active) {
      if (c.def.kind !== "name") continue;
      const excess = totalWidth(active) - availableWidth;
      if (excess <= 0) break;
      const shrink = Math.min(excess, Math.max(0, c.width - c.minWidth));
      c.width -= shrink;
    }
  }

  // 2. Shrink path columns down to minWidth
  if (totalWidth(active) > availableWidth) {
    for (const c of active) {
      if (c.def.kind !== "path") continue;
      const excess = totalWidth(active) - availableWidth;
      if (excess <= 0) break;
      const shrink = Math.min(excess, Math.max(0, c.width - c.minWidth));
      c.width -= shrink;
    }
  }

  // 3. Drop columns to the right of name (rightmost first)
  while (totalWidth(active) > availableWidth && active.length > 1) {
    const nameIdx = Math.max(0, active.findIndex((c) => c.def.kind === "name"));
    if (active.length - 1 > nameIdx) {
      active.pop();
    } else {
      break;
    }
  }

  // 4. Drop columns to the left of name (furthest first, keeping immediate left column)
  while (totalWidth(active) > availableWidth && active.length > 1) {
    const nameIdx = active.findIndex((c) => c.def.kind === "name");
    if (nameIdx > 1) {
      active.shift();
    } else {
      break;
    }
  }

  // 5. If still overflowing, shrink name further down to 4 chars (never truncate number/age/key).
  if (totalWidth(active) > availableWidth) {
    for (const c of active) {
      if (c.def.kind !== "name") continue;
      const excess = totalWidth(active) - availableWidth;
      if (excess <= 0) break;
      const shrink = Math.min(excess, Math.max(0, c.width - 4));
      c.width -= shrink;
    }
  }

  // 6. Last resort: drop remaining non-name columns (keeping numbers/ages/keys uncut)
  while (totalWidth(active) > availableWidth && active.length > 1) {
    const dropIdx = active.findIndex((c) => c.def.kind !== "name");
    if (dropIdx >= 0) active.splice(dropIdx, 1);
    else break;
  }

  const columns: ComputedColumn<T>[] = active.map((c) => ({
    def: c.def,
    width: c.width,
    align: c.align,
  }));

  const headerLine = columns
    .map((c) => alignText(c.def.header, c.width, c.align))
    .join(GAP);

  const formatRowCells = (row: T): string[] =>
    columns.map((c) => alignText(formatCellValue(c.def, row, c.width), c.width, c.align));

  return {
    columns,
    headerLine,
    formatRowCells,
    separator: GAP,
  };
}
