import { encodeRGBAtoPNG } from "./kittyGraphics.js";
import type { ThemePalette } from "./theme.js";

export type RGB = [number, number, number];

export const BRAND_WIDTH_PX = 256;
export const BRAND_HEIGHT_PX = 96;
export const BRAND_COLS = 16;
export const BRAND_ROWS = 3;

export const AID_FALLBACK_LINES: readonly string[] = [
  " ▄▀▄  █     ▄█",
  " █▀█  █ ▀▀ █ █",
  " ▀ ▀  ▀     ▀█",
];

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

  clearCircleAlpha(cx: number, cy: number, r: number): void {
    const ix0 = Math.max(0, Math.floor(cx - r - 1.5));
    const iy0 = Math.max(0, Math.floor(cy - r - 1.5));
    const ix1 = Math.min(this.width - 1, Math.ceil(cx + r + 1.5));
    const iy1 = Math.min(this.height - 1, Math.ceil(cy + r + 1.5));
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
          const gradT = clamp01(((px - x0) / Math.max(1, x1 - x0)) * 0.65 + ((py - y0) / Math.max(1, y1 - y0)) * 0.35);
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
 * Renders the single compact anti-aliased AI-d emblem + geometric wordmark on a
 * transparent canvas, colored strictly from the active ThemePalette.
 */
export function renderAidBrandPNG(theme: ThemePalette): Buffer {
  const c = new Canvas(BRAND_WIDTH_PX, BRAND_HEIGHT_PX);
  const gold = parseHexColor(theme.gold);
  const secondary = parseHexColor(theme.id === "ollie" ? theme.accent : theme.amber);
  const accent = parseHexColor(theme.accent);
  const textCol = parseHexColor(theme.text);
  const dCol = theme.id === "ollie" ? accent : gold;

  // Compact diamond daemon emblem
  const ecx = 42;
  const ecy = 48;
  c.strokeDiamondRing(ecx, ecy, 34, 7, gold, secondary);
  c.fillCircle(ecx, ecy, 14, secondary, 0.2);
  c.fillCircle(ecx, ecy, 8.5, gold, 1);

  // Wordmark: "AI-d"
  c.drawThickSegment(94, 73, 114, 23, 9.5, textCol);
  c.drawThickSegment(114, 23, 134, 73, 9.5, textCol);
  c.fillRoundedRect(102, 51, 24, 8, 3, textCol);

  c.fillRoundedRect(150, 20, 10, 56, 3.5, textCol);
  c.fillRoundedRect(144, 20, 22, 7.5, 3, textCol);
  c.fillRoundedRect(144, 68.5, 22, 7.5, 3, textCol);

  c.fillRoundedRect(175, 46, 18, 8, 3.5, (px) => mixRGB(gold, secondary, (px - 175) / 18));

  const dcx = 221;
  const dcy = 55;
  c.fillCircle(dcx, dcy, 20, dCol);
  c.fillRoundedRect(231, 18, 10.5, 58, 4, (_px, py) => mixRGB(gold, dCol, (py - 18) / 58));
  c.clearCircleAlpha(dcx, dcy, 10.5);

  return c.toPNG();
}
