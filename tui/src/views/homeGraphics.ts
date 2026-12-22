import type { ProxyTrace, Session } from "../client/uds-client.js";
import { encodeRGBAtoPNG } from "./kittyGraphics.js";
import type { ThemePalette } from "./theme.js";

export type RGB = [number, number, number];

export const BRAND_WIDTH_PX = 288;
export const BRAND_HEIGHT_PX = 96;
export const BRAND_COLS = 18;
export const BRAND_ROWS = 3;

export const CHART_WIDTH_PX = 288;
export const CHART_HEIGHT_PX = 96;
export const CHART_COLS = 18;
export const CHART_ROWS = 3;

export const AID_FALLBACK_LINES: readonly string[] = [
  " ▄▀▄  █      ▄█",
  " █▀█  █ ▀▀▀ █ █",
  " ▀ ▀  ▀      ▀█",
];

const SPARK_BLOCKS = ["▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"];

export function parseHexColor(hex: string): RGB {
  const clean = hex.trim().replace(/^#/, "");
  if (clean.length !== 6) return [232, 226, 213];
  const r = Number.parseInt(clean.slice(0, 2), 16);
  const g = Number.parseInt(clean.slice(2, 4), 16);
  const b = Number.parseInt(clean.slice(4, 6), 16);
  if (Number.isNaN(r) || Number.isNaN(g) || Number.isNaN(b)) return [232, 226, 213];
  return [r, g, b];
}

function clamp01(v: number): number {
  return v < 0 ? 0 : v > 1 ? 1 : v;
}

function smoothstep(edge0: number, edge1: number, x: number): number {
  const t = clamp01((x - edge0) / (edge1 - edge0));
  return t * t * (3 - 2 * t);
}

function mixRGB(a: RGB, b: RGB, t: number): RGB {
  const k = clamp01(t);
  return [
    Math.round(a[0] + (b[0] - a[0]) * k),
    Math.round(a[1] + (b[1] - a[1]) * k),
    Math.round(a[2] + (b[2] - a[2]) * k),
  ];
}

class Canvas {
  readonly width: number;
  readonly height: number;
  readonly rgba: Uint8Array;

  constructor(width: number, height: number) {
    this.width = width;
    this.height = height;
    this.rgba = new Uint8Array(width * height * 4);
  }

  blendPixel(x: number, y: number, color: RGB, alpha: number): void {
    if (x < 0 || y < 0 || x >= this.width || y >= this.height || alpha <= 0) return;
    const idx = (y * this.width + x) * 4;
    const srcA = clamp01(alpha);
    const dstA = this.rgba[idx + 3]! / 255;
    const outA = srcA + dstA * (1 - srcA);
    if (outA <= 0) return;
    this.rgba[idx] = Math.round((color[0] * srcA + this.rgba[idx]! * dstA * (1 - srcA)) / outA);
    this.rgba[idx + 1] = Math.round((color[1] * srcA + this.rgba[idx + 1]! * dstA * (1 - srcA)) / outA);
    this.rgba[idx + 2] = Math.round((color[2] * srcA + this.rgba[idx + 2]! * dstA * (1 - srcA)) / outA);
    this.rgba[idx + 3] = Math.round(outA * 255);
  }

  clearRectAlpha(x0: number, y0: number, x1: number, y1: number, cx: number, cy: number, r: number): void {
    const ix0 = Math.max(0, Math.floor(x0));
    const iy0 = Math.max(0, Math.floor(y0));
    const ix1 = Math.min(this.width - 1, Math.ceil(x1));
    const iy1 = Math.min(this.height - 1, Math.ceil(y1));
    for (let y = iy0; y <= iy1; y++) {
      for (let x = ix0; x <= ix1; x++) {
        const d = Math.hypot(x + 0.5 - cx, y + 0.5 - cy) - r;
        const keep = smoothstep(-0.8, 0.8, d);
        const idx = (y * this.width + x) * 4;
        this.rgba[idx + 3] = Math.round(this.rgba[idx + 3]! * keep);
      }
    }
  }

  fillCircle(cx: number, cy: number, r: number, color: RGB, alpha = 1): void {
    const x0 = Math.max(0, Math.floor(cx - r - 1.5));
    const y0 = Math.max(0, Math.floor(cy - r - 1.5));
    const x1 = Math.min(this.width - 1, Math.ceil(cx + r + 1.5));
    const y1 = Math.min(this.height - 1, Math.ceil(cy + r + 1.5));
    for (let y = y0; y <= y1; y++) {
      for (let x = x0; x <= x1; x++) {
        const d = Math.hypot(x + 0.5 - cx, y + 0.5 - cy) - r;
        const cov = 1 - smoothstep(-0.7, 0.7, d);
        if (cov > 0) this.blendPixel(x, y, color, cov * alpha);
      }
    }
  }

  fillRoundedRect(
    x: number,
    y: number,
    w: number,
    h: number,
    r: number,
    colorOrFn: RGB | ((px: number, py: number) => RGB),
    alpha = 1,
  ): void {
    const rad = Math.min(r, w / 2, h / 2);
    const cx = x + w / 2;
    const cy = y + h / 2;
    const hx = w / 2 - rad;
    const hy = h / 2 - rad;
    const x0 = Math.max(0, Math.floor(x - 1.5));
    const y0 = Math.max(0, Math.floor(y - 1.5));
    const x1 = Math.min(this.width - 1, Math.ceil(x + w + 1.5));
    const y1 = Math.min(this.height - 1, Math.ceil(y + h + 1.5));
    for (let py = y0; py <= y1; py++) {
      for (let px = x0; px <= x1; px++) {
        const dx = Math.abs(px + 0.5 - cx) - hx;
        const dy = Math.abs(py + 0.5 - cy) - hy;
        const dist = Math.hypot(Math.max(dx, 0), Math.max(dy, 0)) + Math.min(Math.max(dx, dy), 0) - rad;
        const cov = 1 - smoothstep(-0.7, 0.7, dist);
        if (cov > 0) {
          const c = typeof colorOrFn === "function" ? colorOrFn(px, py) : colorOrFn;
          this.blendPixel(px, py, c, cov * alpha);
        }
      }
    }
  }

  drawThickSegment(
    ax: number,
    ay: number,
    bx: number,
    by: number,
    thickness: number,
    colorOrFn: RGB | ((px: number, py: number) => RGB),
    alpha = 1,
  ): void {
    const r = thickness / 2;
    const abx = bx - ax;
    const aby = by - ay;
    const abLenSq = abx * abx + aby * aby || 1;
    const x0 = Math.max(0, Math.floor(Math.min(ax, bx) - r - 1.5));
    const y0 = Math.max(0, Math.floor(Math.min(ay, by) - r - 1.5));
    const x1 = Math.min(this.width - 1, Math.ceil(Math.max(ax, bx) + r + 1.5));
    const y1 = Math.min(this.height - 1, Math.ceil(Math.max(ay, by) + r + 1.5));
    for (let py = y0; py <= y1; py++) {
      for (let px = x0; px <= x1; px++) {
        const ppx = px + 0.5;
        const ppy = py + 0.5;
        const t = clamp01(((ppx - ax) * abx + (ppy - ay) * aby) / abLenSq);
        const cx = ax + abx * t;
        const cy = ay + aby * t;
        const dist = Math.hypot(ppx - cx, ppy - cy) - r;
        const cov = 1 - smoothstep(-0.7, 0.7, dist);
        if (cov > 0) {
          const c = typeof colorOrFn === "function" ? colorOrFn(px, py) : colorOrFn;
          this.blendPixel(px, py, c, cov * alpha);
        }
      }
    }
  }

  strokeDiamondRing(
    cx: number,
    cy: number,
    radius: number,
    thickness: number,
    colorA: RGB,
    colorB: RGB,
  ): void {
    const half = thickness / 2;
    const x0 = Math.max(0, Math.floor(cx - radius - half - 2));
    const y0 = Math.max(0, Math.floor(cy - radius - half - 2));
    const x1 = Math.min(this.width - 1, Math.ceil(cx + radius + half + 2));
    const y1 = Math.min(this.height - 1, Math.ceil(cy + radius + half + 2));
    for (let py = y0; py <= y1; py++) {
      for (let px = x0; px <= x1; px++) {
        const dx = Math.abs(px + 0.5 - cx);
        const dy = Math.abs(py + 0.5 - cy);
        const manhattan = (dx + dy) / Math.SQRT2;
        const ringDist = Math.abs(manhattan - radius / Math.SQRT2) - half;
        const cov = 1 - smoothstep(-0.7, 0.7, ringDist);
        if (cov > 0) {
          const gradT = clamp01((px - x0) / Math.max(1, x1 - x0) * 0.65 + (py - y0) / Math.max(1, y1 - y0) * 0.35);
          this.blendPixel(px, py, mixRGB(colorA, colorB, gradT), cov);
        }
      }
    }
  }

  toPNG(): Buffer {
    return encodeRGBAtoPNG(this.width, this.height, this.rgba);
  }
}

/**
 * Renders the anti-aliased AI-d emblem + bold geometric wordmark on a transparent canvas,
 * colored strictly from the active ThemePalette.
 */
export function renderAidBrandPNG(theme: ThemePalette): Buffer {
  const c = new Canvas(BRAND_WIDTH_PX, BRAND_HEIGHT_PX);
  const gold = parseHexColor(theme.gold);
  const secondary = parseHexColor(theme.id === "ollie" ? theme.accent : theme.amber);
  const accent = parseHexColor(theme.accent);
  const textCol = parseHexColor(theme.text);
  const dCol = theme.id === "ollie" ? accent : gold;

  // Left daemon emblem: diamond ring + glowing inner core + 4 cardinal ticks.
  const ecx = 46;
  const ecy = 48;
  c.strokeDiamondRing(ecx, ecy, 38, 7.5, gold, secondary);
  c.fillCircle(ecx, ecy, 15, secondary, 0.2);
  c.fillCircle(ecx, ecy, 9.5, gold, 1);
  // Subtle hub ticks
  c.drawThickSegment(ecx, 5, ecx, 13, 3.2, gold, 0.9);
  c.drawThickSegment(ecx, 83, ecx, 91, 3.2, secondary, 0.9);
  c.drawThickSegment(3, ecy, 11, ecy, 3.2, gold, 0.9);
  c.drawThickSegment(81, ecy, 89, ecy, 3.2, secondary, 0.9);

  // Wordmark: "AI-d" (y: 20..76)
  // "A"
  c.drawThickSegment(106, 75, 128, 22, 10.5, textCol);
  c.drawThickSegment(128, 22, 150, 75, 10.5, textCol);
  c.fillRoundedRect(114, 51, 28, 9, 3, textCol);

  // "I"
  c.fillRoundedRect(168, 19, 11, 59, 4, textCol);
  c.fillRoundedRect(161, 19, 25, 8, 3, textCol);
  c.fillRoundedRect(161, 70, 25, 8, 3, textCol);

  // "-" forged hyphen in theme gold
  c.fillRoundedRect(198, 46, 22, 9, 4, (px) => mixRGB(gold, secondary, (px - 198) / 22));

  // "d" geometric lowercase bowl + ascender + transparent counter
  const dcx = 249;
  const dcy = 56;
  c.fillCircle(dcx, dcy, 22, dCol);
  c.fillRoundedRect(260, 17, 11.5, 61, 4.5, (px, py) => mixRGB(gold, dCol, (py - 17) / 61));
  c.clearRectAlpha(dcx - 13, dcy - 13, dcx + 13, dcy + 13, dcx, dcy, 11.5);

  return c.toPNG();
}

/**
 * Renders a compact live telemetry mini-graphic for the Home screen:
 * - When proxy traces exist: TTFT latency bars (up to 16 newest) with repair indicator dots.
 * - Else when sessions exist: horizontal segmented status distribution bar.
 * - Else: crisp daemon heartbeat waveform.
 */
export function renderActivityChartPNG(
  theme: ThemePalette,
  traces: ProxyTrace[],
  sessions: Session[],
): Buffer {
  const c = new Canvas(CHART_WIDTH_PX, CHART_HEIGHT_PX);
  const border = parseHexColor(theme.border);
  const gold = parseHexColor(theme.gold);
  const ok = parseHexColor(theme.success);
  const warn = parseHexColor(theme.warning);
  const err = parseHexColor(theme.error);
  const info = parseHexColor(theme.info);
  const muted = parseHexColor(theme.muted);

  const baseY = 80;
  // Subtle baseline rule
  c.fillRoundedRect(10, baseY, CHART_WIDTH_PX - 20, 3, 1.5, border, 0.9);

  if (traces.length > 0) {
    const recent = [...traces].slice(0, 16).reverse();
    const maxTtft = Math.max(600, ...recent.map((t) => t.ttft_ms));
    const slotW = (CHART_WIDTH_PX - 24) / Math.max(recent.length, 1);
    const barW = Math.min(13, Math.max(6, slotW - 5));
    const maxH = 56;
    recent.forEach((tr, idx) => {
      const h = Math.max(8, Math.round((Math.max(10, tr.ttft_ms) / maxTtft) * maxH));
      const x = 12 + idx * slotW + (slotW - barW) / 2;
      const y = baseY - h - 3;
      const col = tr.ttft_ms < 500 ? ok : tr.ttft_ms < 1500 ? warn : err;
      c.fillRoundedRect(x, y, barW, h, Math.min(4, barW / 2), col, 0.95);
      if (tr.repairs.length > 0) {
        c.fillCircle(x + barW / 2, Math.max(9, y - 6), 3.4, gold, 1);
      }
    });
    return c.toPNG();
  }

  if (sessions.length > 0) {
    const counts = {
      approval: sessions.filter((s) => s.status === "waiting_approval").length,
      running: sessions.filter((s) => s.status === "running").length,
      queued: sessions.filter((s) => s.status === "queued").length,
      failed: sessions.filter((s) => s.status === "failed").length,
      idle: sessions.filter((s) => !s.status || s.status === "idle").length,
    };
    const total = Math.max(1, sessions.length);
    const barX = 16;
    const barW = CHART_WIDTH_PX - 32;
    const segs: Array<[number, RGB]> = [
      [counts.approval, warn],
      [counts.running, gold],
      [counts.queued, info],
      [counts.failed, err],
      [counts.idle, muted],
    ];
    let curX = barX;
    for (const [n, col] of segs) {
      if (n <= 0) continue;
      const w = Math.max(10, Math.round((n / total) * barW) - 3);
      const clippedW = Math.min(w, barX + barW - curX);
      if (clippedW > 0) {
        c.fillRoundedRect(curX, 40, clippedW, 20, 6, col, 0.92);
        curX += clippedW + 3;
      }
    }
    return c.toPNG();
  }

  // Heartbeat waveform when completely idle (no traces, no sessions)
  const pts: Array<[number, number]> = [
    [16, 52],
    [76, 52],
    [98, 52],
    [116, 26],
    [136, 70],
    [156, 22],
    [176, 58],
    [194, 52],
    [272, 52],
  ];
  for (let i = 0; i < pts.length - 1; i++) {
    const [ax, ay] = pts[i]!;
    const [bx, by] = pts[i + 1]!;
    c.drawThickSegment(ax, ay, bx, by, 4.5, (px) => mixRGB(info, gold, Math.abs(px - 144) < 38 ? 0.8 : 0.1), 0.9);
  }
  c.fillCircle(156, 22, 6, gold, 1);
  return c.toPNG();
}

export function formatSparklineFallback(traces: ProxyTrace[], sessions: Session[]): string {
  if (traces.length > 0) {
    const recent = [...traces].slice(0, 12).reverse();
    const max = Math.max(400, ...recent.map((t) => t.ttft_ms));
    return recent
      .map((t) => {
        const idx = Math.min(SPARK_BLOCKS.length - 1, Math.max(0, Math.floor((t.ttft_ms / max) * (SPARK_BLOCKS.length - 1))));
        return SPARK_BLOCKS[idx]!;
      })
      .join("");
  }
  if (sessions.length === 0) return "────╱╲────";
  const running = sessions.filter((s) => s.status === "running").length;
  const apr = sessions.filter((s) => s.status === "waiting_approval").length;
  return `${apr > 0 ? `!${apr} ` : ""}${running > 0 ? `▸${running} ` : ""}·${sessions.length}`;
}
