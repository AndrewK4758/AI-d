import { deflateSync } from "node:zlib";

export type GraphicsMode = "auto" | "on" | "off";

/**
 * First 40 entries from kovidgoyal/kitty/gen/rowcolumn-diacritics.txt (Combining Class 230).
 * Index n encodes 0-based row or column n in Kitty Unicode placeholder cells (U+10EEEE).
 */
export const KITTY_DIACRITICS: readonly number[] = [
  0x0305, 0x030d, 0x030e, 0x0310, 0x0312, 0x033d, 0x033e, 0x033f,
  0x0346, 0x034a, 0x034b, 0x034c, 0x0350, 0x0351, 0x0352, 0x0357,
  0x035b, 0x0363, 0x0364, 0x0365, 0x0366, 0x0367, 0x0368, 0x0369,
  0x036a, 0x036b, 0x036c, 0x036d, 0x036e, 0x036f, 0x0483, 0x0484,
  0x0485, 0x0486, 0x0487, 0x0592, 0x0593, 0x0594, 0x0595, 0x0597,
];

export const KITTY_PLACEHOLDER_CHAR = "\u{10EEEE}";

const PNG_SIGNATURE = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);

const CRC32_TABLE = (() => {
  const table = new Uint32Array(256);
  for (let i = 0; i < 256; i++) {
    let c = i;
    for (let k = 0; k < 8; k++) {
      c = (c & 1) !== 0 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    }
    table[i] = c >>> 0;
  }
  return table;
})();

function crc32(buf: Buffer): number {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    c = CRC32_TABLE[(c ^ buf[i]!) & 0xff]! ^ (c >>> 8);
  }
  return (c ^ 0xffffffff) >>> 0;
}

function pngChunk(type: string, data: Buffer): Buffer {
  const typeBuf = Buffer.from(type, "ascii");
  const lenBuf = Buffer.alloc(4);
  lenBuf.writeUInt32BE(data.length, 0);
  const crcInput = Buffer.concat([typeBuf, data]);
  const crcBuf = Buffer.alloc(4);
  crcBuf.writeUInt32BE(crc32(crcInput), 0);
  return Buffer.concat([lenBuf, typeBuf, data, crcBuf]);
}

/**
 * Encodes raw 8-bit RGBA pixels (length = width * height * 4) into a valid PNG buffer
 * using only Node's built-in zlib.deflateSync.
 */
export function encodeRGBAtoPNG(width: number, height: number, rgba: Uint8Array): Buffer {
  const expected = width * height * 4;
  if (width <= 0 || height <= 0 || rgba.length !== expected) {
    throw new Error(`Invalid RGBA buffer for ${width}x${height}: got ${rgba.length} bytes, want ${expected}`);
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 6; // color type RGBA
  ihdr[10] = 0; // compression deflate
  ihdr[11] = 0; // filter adaptive
  ihdr[12] = 0; // no interlace

  const stride = width * 4;
  const raw = Buffer.alloc((stride + 1) * height);
  for (let y = 0; y < height; y++) {
    const rowStart = y * (stride + 1);
    raw[rowStart] = 0; // filter type 0 (None)
    raw.set(rgba.subarray(y * stride, (y + 1) * stride), rowStart + 1);
  }
  const compressed = deflateSync(raw, { level: 6 });

  return Buffer.concat([
    PNG_SIGNATURE,
    pngChunk("IHDR", ihdr),
    pngChunk("IDAT", compressed),
    pngChunk("IEND", Buffer.alloc(0)),
  ]);
}

export interface KittyGraphicsDetection {
  supported: boolean;
  enabled: boolean;
  reason: string;
}

export function detectKittyGraphics(opts: {
  isTTY: boolean;
  env: NodeJS.ProcessEnv;
  args?: string[];
  mode?: GraphicsMode;
}): KittyGraphicsDetection {
  const args = opts.args ?? [];
  const env = opts.env;
  const mode = opts.mode ?? "auto";

  const termProgram = env.TERM_PROGRAM ?? "";
  const term = env.TERM ?? "";
  const inTmux = Boolean(env.TMUX);
  let supported = false;
  let detectReason = "terminal does not advertise Kitty graphics";

  if (!opts.isTTY) {
    detectReason = "stdout is not a TTY";
  } else if (inTmux) {
    detectReason = "inside tmux (passthrough disabled)";
  } else if (termProgram === "ghostty" || Boolean(env.GHOSTTY_RESOURCES_DIR)) {
    supported = true;
    detectReason = "Ghostty detected";
  } else if (Boolean(env.KITTY_WINDOW_ID) || term.includes("kitty")) {
    supported = true;
    detectReason = "Kitty detected";
  } else if (termProgram === "WezTerm") {
    supported = true;
    detectReason = "WezTerm detected";
  }

  if (args.includes("--no-graphics") || env.AID_GRAPHICS === "0") {
    return { supported, enabled: false, reason: "disabled via --no-graphics / AID_GRAPHICS=0" };
  }
  if (args.includes("--graphics") || env.AID_GRAPHICS === "1") {
    return { supported, enabled: true, reason: "forced via --graphics / AID_GRAPHICS=1" };
  }
  if (mode === "off") {
    return { supported, enabled: false, reason: "turned off in Settings" };
  }
  if (mode === "on") {
    return { supported, enabled: true, reason: "turned on in Settings" };
  }
  return { supported, enabled: supported, reason: detectReason };
}

/**
 * Encodes a PNG buffer as a Kitty Graphics Protocol U=1 virtual placement upload sequence.
 * Base64 payloads > 4096 bytes are split into compliant m=1 / m=0 chunks.
 */
export function buildKittyUploadSequence(
  imageId: number,
  pngBytes: Buffer,
  cols: number,
  rows: number,
): string {
  const b64 = pngBytes.toString("base64");
  const chunkSize = 4096;
  if (b64.length <= chunkSize) {
    return `\x1b_Ga=T,U=1,f=100,i=${imageId},c=${cols},r=${rows},q=2;${b64}\x1b\\`;
  }
  const parts: string[] = [];
  for (let offset = 0; offset < b64.length; offset += chunkSize) {
    const chunk = b64.slice(offset, offset + chunkSize);
    const isFirst = offset === 0;
    const more = offset + chunkSize < b64.length ? 1 : 0;
    if (isFirst) {
      parts.push(`\x1b_Ga=T,U=1,f=100,i=${imageId},c=${cols},r=${rows},q=2,m=${more};${chunk}\x1b\\`);
    } else {
      parts.push(`\x1b_Gm=${more};${chunk}\x1b\\`);
    }
  }
  return parts.join("");
}

export function buildKittyDeleteSequence(imageId: number): string {
  return `\x1b_Ga=d,d=i,i=${imageId},q=2;\x1b\\`;
}

/**
 * Generates rows of U+10EEEE Unicode placeholder cells with 24-bit foreground RGB
 * encoding imageId and combining diacritics encoding (row, col).
 */
export function buildPlaceholderRows(imageId: number, cols: number, rows: number): string[] {
  if (cols > KITTY_DIACRITICS.length || rows > KITTY_DIACRITICS.length) {
    throw new Error(`Placeholder grid ${cols}x${rows} exceeds diacritic table (${KITTY_DIACRITICS.length})`);
  }
  const rByte = (imageId >>> 16) & 0xff;
  const gByte = (imageId >>> 8) & 0xff;
  const bByte = imageId & 0xff;
  const out: string[] = [];
  for (let r = 0; r < rows; r++) {
    const rowMark = String.fromCodePoint(KITTY_DIACRITICS[r]!);
    let cells = "";
    for (let c = 0; c < cols; c++) {
      const colMark = String.fromCodePoint(KITTY_DIACRITICS[c]!);
      cells += `${KITTY_PLACEHOLDER_CHAR}${rowMark}${colMark}`;
    }
    out.push(`\x1b[38;2;${rByte};${gByte};${bByte}m${cells}\x1b[39m`);
  }
  return out;
}
