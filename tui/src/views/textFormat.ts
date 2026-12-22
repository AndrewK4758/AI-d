export type TextAlign = "left" | "center" | "right";

export interface ListItem {
  ordered: boolean;
  number?: number;
  checked?: boolean;
  indent: number;
  text: string;
}

export type MarkdownBlock =
  | { kind: "heading"; level: 1 | 2 | 3 | 4 | 5 | 6; text: string }
  | { kind: "paragraph"; lines: string[] }
  | { kind: "code"; lang: string; lines: string[]; unclosed: boolean }
  | { kind: "list"; items: ListItem[] }
  | { kind: "blockquote"; lines: string[] }
  | { kind: "table"; headers: string[]; alignments: TextAlign[]; rows: string[][] }
  | { kind: "hr" };

export type InlineToken =
  | { kind: "text"; text: string }
  | { kind: "code"; text: string }
  | { kind: "bold"; text: string }
  | { kind: "italic"; text: string }
  | { kind: "bold_italic"; text: string }
  | { kind: "strike"; text: string }
  | { kind: "link"; label: string; url: string };

export type CodeTokenKind =
  | "plain"
  | "keyword"
  | "string"
  | "comment"
  | "number"
  | "type"
  | "flag"
  | "diff_add"
  | "diff_del"
  | "diff_hunk";

export interface CodeToken {
  kind: CodeTokenKind;
  text: string;
}

export interface MarkdownTableLayout {
  colWidths: number[];
  headerLines: string[];
  separatorLine: string;
  bodyRows: string[][];
}

export const PROSE_MAX_MEASURE = 84;

export function proseMeasure(availableWidth: number): number {
  return Math.max(20, Math.min(availableWidth, PROSE_MAX_MEASURE));
}

function wrapSingleLine(line: string, width: number): string[] {
  const maxW = Math.max(8, width);
  if (line.length === 0) return [""];
  if (line.length <= maxW) return [line];

  const out: string[] = [];
  const words = line.split(/(\s+)/);
  let current = "";

  for (const part of words) {
    if (!part) continue;
    const isSpace = /^\s+$/.test(part);
    if (isSpace) {
      if (current.length > 0 && current.length + part.length <= maxW) {
        current += part;
      } else if (current.length > 0) {
        out.push(current.trimEnd());
        current = "";
      }
      continue;
    }

    if (part.length > maxW) {
      if (current.trim().length > 0) {
        out.push(current.trimEnd());
        current = "";
      }
      let pos = 0;
      while (pos < part.length) {
        out.push(part.slice(pos, pos + maxW));
        pos += maxW;
      }
      continue;
    }

    if (current.length + part.length <= maxW) {
      current += part;
    } else {
      if (current.trim().length > 0) {
        out.push(current.trimEnd());
      }
      current = part;
    }
  }

  if (current.length > 0) {
    out.push(current.trimEnd());
  }
  return out.length > 0 ? out : [""];
}

/**
 * Wraps text at word boundaries, preserving explicit newlines and blank lines.
 * Hard-breaks oversized single tokens (URLs, hashes, paths) without losing characters.
 */
export function wrapText(text: string, width: number): string[] {
  const maxW = Math.max(8, width);
  const normalized = text.replace(/\r\n/g, "\n").replace(/\r/g, "\n");
  const lines = normalized.split("\n");
  const out: string[] = [];
  for (const line of lines) {
    for (const wrapped of wrapSingleLine(line, maxW)) {
      out.push(wrapped);
    }
  }
  return out;
}

const FENCE_OPEN_RE = /^\s{0,3}(`{3,}|~{3,})(\S*)\s*$/;
const HEADING_RE = /^(#{1,6})\s+(.+?)\s*#*$/;
const HR_RE = /^\s*(?:---+|\*\*\*+|___+)\s*$/;
const TABLE_SEP_RE = /^\s*\|?\s*:?-{2,}:?\s*(?:\|\s*:?-{2,}:?\s*)*\|?\s*$/;
const BLOCKQUOTE_RE = /^\s*>\s?(.*)$/;
const TASK_LIST_RE = /^(\s*)[-*+]\s+\[([ xX])\]\s+(.*)$/;
const UNORDERED_LIST_RE = /^(\s*)[-*+]\s+(.*)$/;
const ORDERED_LIST_RE = /^(\s*)(\d+)[.)]\s+(.*)$/;

function splitTableCells(line: string): string[] {
  let s = line.trim();
  if (s.startsWith("|")) s = s.slice(1);
  if (s.endsWith("|") && !s.endsWith("\\|")) s = s.slice(0, -1);

  const cells: string[] = [];
  let cur = "";
  for (let i = 0; i < s.length; i++) {
    const ch = s[i]!;
    if (ch === "\\" && i + 1 < s.length && s[i + 1] === "|") {
      cur += "|";
      i++;
      continue;
    }
    if (ch === "|") {
      cells.push(cur.trim());
      cur = "";
      continue;
    }
    cur += ch;
  }
  cells.push(cur.trim());
  return cells;
}

function parseTableAlignments(sepLine: string, count: number): TextAlign[] {
  const raw = splitTableCells(sepLine);
  const out: TextAlign[] = [];
  for (let i = 0; i < count; i++) {
    const cell = (raw[i] ?? "").trim();
    if (cell.startsWith(":") && cell.endsWith(":")) out.push("center");
    else if (cell.endsWith(":")) out.push("right");
    else out.push("left");
  }
  return out;
}

function normalizeRow(cells: string[], count: number): string[] {
  if (cells.length === count) return cells;
  if (cells.length > count) return cells.slice(0, count);
  return [...cells, ...Array<string>(count - cells.length).fill("")];
}

function matchListLine(line: string): { item: ListItem; leadingSpaces: number } | null {
  const task = TASK_LIST_RE.exec(line);
  if (task) {
    const spaces = task[1]!.length;
    return {
      leadingSpaces: spaces,
      item: {
        ordered: false,
        checked: task[2]!.toLowerCase() === "x",
        indent: Math.min(3, Math.floor(spaces / 2)),
        text: task[3]!,
      },
    };
  }
  const ul = UNORDERED_LIST_RE.exec(line);
  if (ul) {
    const spaces = ul[1]!.length;
    return {
      leadingSpaces: spaces,
      item: {
        ordered: false,
        indent: Math.min(3, Math.floor(spaces / 2)),
        text: ul[2]!,
      },
    };
  }
  const ol = ORDERED_LIST_RE.exec(line);
  if (ol) {
    const spaces = ol[1]!.length;
    return {
      leadingSpaces: spaces,
      item: {
        ordered: true,
        number: Number.parseInt(ol[2]!, 10),
        indent: Math.min(3, Math.floor(spaces / 2)),
        text: ol[3]!,
      },
    };
  }
  return null;
}

/**
 * Parses Markdown into structured blocks, handling headings, paragraphs,
 * fenced code (including unclosed streaming fences), lists/checklists,
 * blockquotes, GFM tables, and horizontal rules.
 */
export function parseMarkdownBlocks(markdown: string): MarkdownBlock[] {
  const normalized = markdown.replace(/\r\n/g, "\n").replace(/\r/g, "\n");
  const lines = normalized.split("\n");
  const blocks: MarkdownBlock[] = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i]!;

    if (line.trim() === "") {
      i++;
      continue;
    }

    // Fenced code block
    const fenceMatch = FENCE_OPEN_RE.exec(line);
    if (fenceMatch) {
      const marker = fenceMatch[1]!;
      const fenceChar = marker[0]!;
      const fenceLen = marker.length;
      const lang = fenceMatch[2] ?? "";
      const codeLines: string[] = [];
      let closed = false;
      i++;
      while (i < lines.length) {
        const cur = lines[i]!;
        const closeRe = new RegExp(`^\\s{0,3}\\${fenceChar}{${fenceLen},}\\s*$`);
        if (closeRe.test(cur)) {
          closed = true;
          i++;
          break;
        }
        codeLines.push(cur);
        i++;
      }
      blocks.push({ kind: "code", lang, lines: codeLines, unclosed: !closed });
      continue;
    }

    // GFM table (must precede HR check because separator lines contain ---)
    if (line.includes("|") && i + 1 < lines.length && TABLE_SEP_RE.test(lines[i + 1]!)) {
      const headers = splitTableCells(line);
      const alignments = parseTableAlignments(lines[i + 1]!, headers.length);
      const rows: string[][] = [];
      i += 2;
      while (i < lines.length) {
        const rowLine = lines[i]!;
        if (rowLine.trim() === "" || !rowLine.includes("|")) break;
        rows.push(normalizeRow(splitTableCells(rowLine), headers.length));
        i++;
      }
      blocks.push({ kind: "table", headers, alignments, rows });
      continue;
    }

    // Heading
    const headingMatch = HEADING_RE.exec(line);
    if (headingMatch) {
      const level = Math.min(6, Math.max(1, headingMatch[1]!.length)) as 1 | 2 | 3 | 4 | 5 | 6;
      blocks.push({ kind: "heading", level, text: headingMatch[2]!.trim() });
      i++;
      continue;
    }

    // Horizontal rule
    if (HR_RE.test(line)) {
      blocks.push({ kind: "hr" });
      i++;
      continue;
    }

    // Blockquote
    const quoteMatch = BLOCKQUOTE_RE.exec(line);
    if (quoteMatch) {
      const qLines: string[] = [quoteMatch[1]!];
      i++;
      while (i < lines.length) {
        const nextQuote = BLOCKQUOTE_RE.exec(lines[i]!);
        if (!nextQuote) break;
        qLines.push(nextQuote[1]!);
        i++;
      }
      blocks.push({ kind: "blockquote", lines: qLines });
      continue;
    }

    // List (unordered, ordered, task)
    const firstList = matchListLine(line);
    if (firstList) {
      const items: ListItem[] = [firstList.item];
      let lastLeading = firstList.leadingSpaces;
      i++;
      while (i < lines.length) {
        const cur = lines[i]!;
        if (cur.trim() === "") break;
        if (
          FENCE_OPEN_RE.test(cur) ||
          HEADING_RE.test(cur) ||
          HR_RE.test(cur) ||
          BLOCKQUOTE_RE.test(cur)
        ) {
          break;
        }
        const nextList = matchListLine(cur);
        if (nextList) {
          items.push(nextList.item);
          lastLeading = nextList.leadingSpaces;
          i++;
          continue;
        }
        const curLeading = cur.match(/^\s*/)?.[0].length ?? 0;
        if (curLeading > lastLeading || curLeading >= 2) {
          items[items.length - 1]!.text += ` ${cur.trim()}`;
          i++;
          continue;
        }
        break;
      }
      blocks.push({ kind: "list", items });
      continue;
    }

    // Paragraph (preserve explicit line breaks within the paragraph)
    const paraLines: string[] = [line];
    i++;
    while (i < lines.length) {
      const cur = lines[i]!;
      if (cur.trim() === "") break;
      if (
        FENCE_OPEN_RE.test(cur) ||
        HEADING_RE.test(cur) ||
        HR_RE.test(cur) ||
        BLOCKQUOTE_RE.test(cur) ||
        matchListLine(cur) !== null
      ) {
        break;
      }
      if (cur.includes("|") && i + 1 < lines.length && TABLE_SEP_RE.test(lines[i + 1]!)) {
        break;
      }
      paraLines.push(cur);
      i++;
    }
    blocks.push({ kind: "paragraph", lines: paraLines });
  }

  return blocks;
}

const UNDERSCORE_BEFORE_RE = /^[\s([{"']$/;
const UNDERSCORE_AFTER_RE = /^[\s.,;:!?)\]}"']$/;

function pushText(out: InlineToken[], text: string): void {
  if (!text) return;
  const prev = out[out.length - 1];
  if (prev && prev.kind === "text") {
    prev.text += text;
  } else {
    out.push({ kind: "text", text });
  }
}

function pushStyledSpan(out: InlineToken[], kind: "bold" | "italic" | "bold_italic" | "strike", inner: string): void {
  if (!inner.includes("`")) {
    out.push({ kind, text: inner });
    return;
  }
  const parts = parseInlineTokens(inner);
  for (const p of parts) {
    if (p.kind === "code" || p.kind === "link") {
      out.push(p);
    } else if (p.kind === "text") {
      if (p.text) out.push({ kind, text: p.text });
    } else {
      out.push(p);
    }
  }
}

/**
 * Streaming-safe inline Markdown tokenizer.
 * Precedence: inline code > links > bold+italic > bold > strikethrough > italic.
 * Word-bounded `_italic_` avoids breaking `snake_case_identifiers`.
 * Inline code inside bold/italic/strike spans (e.g. `**Title (\`path\`)**`) is unwrapped cleanly.
 */
export function parseInlineTokens(text: string): InlineToken[] {
  const out: InlineToken[] = [];
  let i = 0;

  while (i < text.length) {
    const ch = text[i]!;

    // 1. Inline code: ``...`` or `...`
    if (ch === "`") {
      const tickCount = text[i + 1] === "`" ? 2 : 1;
      const delim = tickCount === 2 ? "``" : "`";
      const end = text.indexOf(delim, i + tickCount);
      if (end > i + tickCount) {
        out.push({ kind: "code", text: text.slice(i + tickCount, end) });
        i = end + tickCount;
        continue;
      }
      pushText(out, ch);
      i++;
      continue;
    }

    // 2. Link: [label](url) (avoid nested unclosed brackets)
    if (ch === "[") {
      const closeBracket = text.indexOf("]", i + 1);
      if (closeBracket > i + 1 && text[closeBracket + 1] === "(") {
        const inner = text.slice(i + 1, closeBracket);
        if (!inner.includes("[")) {
          const closeParen = text.indexOf(")", closeBracket + 2);
          if (closeParen > closeBracket + 2) {
            const url = text.slice(closeBracket + 2, closeParen).trim();
            if (url && !/\s/.test(url)) {
              out.push({ kind: "link", label: inner, url });
              i = closeParen + 1;
              continue;
            }
          }
        }
      }
      pushText(out, ch);
      i++;
      continue;
    }

    // 3. Bold + italic: ***...***
    if (text.startsWith("***", i)) {
      const end = text.indexOf("***", i + 3);
      if (end > i + 3) {
        const inner = text.slice(i + 3, end);
        if (!inner.startsWith(" ") && !inner.endsWith(" ")) {
          pushStyledSpan(out, "bold_italic", inner);
          i = end + 3;
          continue;
        }
      }
      pushText(out, "***");
      i += 3;
      continue;
    }

    // 4. Bold: **...**
    if (text.startsWith("**", i)) {
      const end = text.indexOf("**", i + 2);
      if (end > i + 2) {
        const inner = text.slice(i + 2, end);
        if (!inner.startsWith(" ") && !inner.endsWith(" ")) {
          pushStyledSpan(out, "bold", inner);
          i = end + 2;
          continue;
        }
      }
      pushText(out, "**");
      i += 2;
      continue;
    }

    // 5. Strikethrough: ~~...~~
    if (text.startsWith("~~", i)) {
      const end = text.indexOf("~~", i + 2);
      if (end > i + 2) {
        const inner = text.slice(i + 2, end);
        if (!inner.startsWith(" ") && !inner.endsWith(" ")) {
          pushStyledSpan(out, "strike", inner);
          i = end + 2;
          continue;
        }
      }
      pushText(out, "~~");
      i += 2;
      continue;
    }

    // 6a. Italic: *...* (non-space edges)
    if (ch === "*" && text[i + 1] && text[i + 1] !== " " && text[i + 1] !== "*") {
      const end = text.indexOf("*", i + 1);
      if (end > i + 1 && text[end - 1] !== " ") {
        pushStyledSpan(out, "italic", text.slice(i + 1, end));
        i = end + 1;
        continue;
      }
      pushText(out, ch);
      i++;
      continue;
    }

    // 6b. Word-bounded italic: _..._ (must not split snake_case_identifiers)
    if (ch === "_") {
      const prevOk = i === 0 || UNDERSCORE_BEFORE_RE.test(text[i - 1]!);
      if (prevOk && text[i + 1] && text[i + 1] !== " " && text[i + 1] !== "_") {
        let searchFrom = i + 1;
        let matchedEnd = -1;
        while (searchFrom < text.length) {
          const end = text.indexOf("_", searchFrom);
          if (end === -1) break;
          const nextOk = end + 1 === text.length || UNDERSCORE_AFTER_RE.test(text[end + 1]!);
          if (end > i + 1 && text[end - 1] !== " " && nextOk) {
            matchedEnd = end;
            break;
          }
          searchFrom = end + 1;
        }
        if (matchedEnd !== -1) {
          pushStyledSpan(out, "italic", text.slice(i + 1, matchedEnd));
          i = matchedEnd + 1;
          continue;
        }
      }
      pushText(out, ch);
      i++;
      continue;
    }

    pushText(out, ch);
    i++;
  }

  return out;
}

function tokenVisibleText(tok: InlineToken): string {
  if (tok.kind === "link") {
    return tok.label === tok.url ? tok.label : `${tok.label} (${tok.url})`;
  }
  return tok.text;
}

function pushWrappedToken(line: InlineToken[], tok: InlineToken): void {
  const txt = tokenVisibleText(tok);
  if (!txt) return;
  const prev = line[line.length - 1];
  if (
    prev &&
    prev.kind === tok.kind &&
    tok.kind !== "link" &&
    prev.kind !== "link"
  ) {
    prev.text += tok.text;
    return;
  }
  if (tok.kind === "link") {
    line.push({ kind: "link", label: tok.label, url: tok.url });
  } else {
    line.push({ ...tok });
  }
}

function trimLineEdges(line: InlineToken[]): InlineToken[] {
  let start = 0;
  let end = line.length;
  while (start < end) {
    const t = line[start]!;
    if (t.kind === "link") break;
    const trimmed = t.text.replace(/^\s+/, "");
    if (!trimmed) {
      start++;
      continue;
    }
    line[start] = { ...t, text: trimmed };
    break;
  }
  while (end > start) {
    const t = line[end - 1]!;
    if (t.kind === "link") break;
    const trimmed = t.text.replace(/\s+$/, "");
    if (!trimmed) {
      end--;
      continue;
    }
    line[end - 1] = { ...t, text: trimmed };
    break;
  }
  return line.slice(start, end);
}

/**
 * Wraps an InlineToken[] stream into visual lines where EVERY returned line has
 * visible character length <= Math.max(8, width), preserving styling across breaks.
 */
export function wrapInlineTokens(tokens: InlineToken[], width: number): InlineToken[][] {
  const maxW = Math.max(8, width);
  if (tokens.length === 0) return [[]];

  // Flatten into atomic pieces: whitespace runs, words, and links.
  const atoms: InlineToken[] = [];
  for (const tok of tokens) {
    if (tok.kind === "link") {
      if (tok.label === tok.url) {
        if (tok.label.length <= maxW) {
          atoms.push(tok);
        } else {
          for (let pos = 0; pos < tok.label.length; pos += maxW) {
            atoms.push({ kind: "link", label: tok.label.slice(pos, pos + maxW), url: tok.label.slice(pos, pos + maxW) });
          }
        }
      } else {
        // Emit label (word-split if oversized) + separate atomic " (url)" text so links wrap cleanly.
        const labelText = tok.label;
        if (labelText.length <= maxW) {
          atoms.push({ kind: "link", label: labelText, url: labelText });
        } else {
          for (const part of labelText.split(/(\s+)/)) {
            if (!part) continue;
            if (/^\s+$/.test(part)) {
              atoms.push({ kind: "text", text: part });
            } else if (part.length <= maxW) {
              atoms.push({ kind: "link", label: part, url: part });
            } else {
              for (let pos = 0; pos < part.length; pos += maxW) {
                const seg = part.slice(pos, pos + maxW);
                atoms.push({ kind: "link", label: seg, url: seg });
              }
            }
          }
        }
        const urlPart = `(${tok.url})`;
        atoms.push({ kind: "text", text: " " });
        if (urlPart.length <= maxW) {
          atoms.push({ kind: "text", text: urlPart });
        } else {
          for (let pos = 0; pos < urlPart.length; pos += maxW) {
            atoms.push({ kind: "text", text: urlPart.slice(pos, pos + maxW) });
          }
        }
      }
      continue;
    }

    const parts = tok.text.split(/(\s+)/);
    for (const part of parts) {
      if (!part) continue;
      atoms.push({ ...tok, text: part });
    }
  }

  const lines: InlineToken[][] = [];
  let current: InlineToken[] = [];
  let curLen = 0;

  const flush = () => {
    const trimmed = trimLineEdges(current);
    lines.push(trimmed);
    current = [];
    curLen = 0;
  };

  for (const atom of atoms) {
    const txt = tokenVisibleText(atom);
    const isSpace = atom.kind !== "link" && /^\s+$/.test(txt);

    if (isSpace) {
      if (curLen === 0) continue; // never start a line with whitespace
      if (curLen + txt.length <= maxW) {
        pushWrappedToken(current, atom);
        curLen += txt.length;
      } else {
        flush();
      }
      continue;
    }

    if (txt.length > maxW && atom.kind !== "link") {
      if (curLen > 0) flush();
      let pos = 0;
      while (pos < txt.length) {
        const seg = txt.slice(pos, pos + maxW);
        pushWrappedToken(current, { ...atom, text: seg });
        curLen = seg.length;
        pos += maxW;
        if (pos < txt.length) flush();
      }
      continue;
    }

    if (curLen + txt.length <= maxW) {
      pushWrappedToken(current, atom);
      curLen += txt.length;
    } else {
      if (curLen > 0) flush();
      if (txt.length > maxW && atom.kind === "link") {
        let pos = 0;
        while (pos < txt.length) {
          const seg = txt.slice(pos, pos + maxW);
          pushWrappedToken(current, { kind: "link", label: seg, url: seg });
          curLen = seg.length;
          pos += maxW;
          if (pos < txt.length) flush();
        }
      } else {
        pushWrappedToken(current, atom);
        curLen = txt.length;
      }
    }
  }

  if (current.length > 0 || lines.length === 0) {
    const trimmed = trimLineEdges(current);
    if (trimmed.length > 0 || lines.length === 0) {
      lines.push(trimmed);
    }
  }

  return lines;
}

const CODE_KEYWORDS = new Set([
  "if",
  "else",
  "for",
  "while",
  "switch",
  "case",
  "default",
  "return",
  "break",
  "continue",
  "func",
  "function",
  "def",
  "class",
  "struct",
  "interface",
  "type",
  "const",
  "let",
  "var",
  "import",
  "export",
  "from",
  "package",
  "go",
  "defer",
  "select",
  "chan",
  "map",
  "range",
  "async",
  "await",
  "try",
  "catch",
  "finally",
  "throw",
  "new",
  "true",
  "false",
  "null",
  "nil",
  "undefined",
  "None",
  "True",
  "False",
  "fn",
  "pub",
  "mut",
  "impl",
  "match",
  "enum",
  "SELECT",
  "FROM",
  "WHERE",
  "INSERT",
  "UPDATE",
  "DELETE",
  "JOIN",
  "AND",
  "OR",
  "AS",
]);

const SHELL_KEYWORDS = new Set([
  "if",
  "then",
  "fi",
  "else",
  "elif",
  "for",
  "do",
  "done",
  "while",
  "export",
  "cd",
  "echo",
  "return",
  "local",
  "source",
  "set",
  "exit",
]);

function pushCodeToken(out: CodeToken[], kind: CodeTokenKind, text: string): void {
  if (!text) return;
  const prev = out[out.length - 1];
  if (prev && prev.kind === kind) {
    prev.text += text;
  } else {
    out.push({ kind, text });
  }
}

function readQuoted(line: string, start: number): number {
  const quote = line[start]!;
  let i = start + 1;
  while (i < line.length) {
    if (line[i] === "\\" && i + 1 < line.length) {
      i += 2;
      continue;
    }
    if (line[i] === quote) {
      return i + 1;
    }
    i++;
  }
  return line.length;
}

/**
 * Lightweight syntax highlighter for fenced code blocks.
 * Supports diff/patch, JSON, shell, and common code languages with graceful fallback.
 */
export function tokenizeCodeLine(line: string, lang: string): CodeToken[] {
  const l = lang.trim().toLowerCase();

  if (l === "diff" || l === "patch") {
    if (line.startsWith("+++") || line.startsWith("---")) return [{ kind: "comment", text: line }];
    if (line.startsWith("@@")) return [{ kind: "diff_hunk", text: line }];
    if (line.startsWith("+")) return [{ kind: "diff_add", text: line }];
    if (line.startsWith("-")) return [{ kind: "diff_del", text: line }];
    return [{ kind: "plain", text: line }];
  }

  const out: CodeToken[] = [];
  let i = 0;

  if (l === "json") {
    while (i < line.length) {
      const ch = line[i]!;
      if (ch === '"') {
        const end = readQuoted(line, i);
        let after = end;
        while (after < line.length && line[after] === " ") after++;
        const isKey = line[after] === ":";
        pushCodeToken(out, isKey ? "type" : "string", line.slice(i, end));
        i = end;
        continue;
      }
      if (/[-\d]/.test(ch)) {
        const m = line.slice(i).match(/^-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/);
        if (m) {
          pushCodeToken(out, "number", m[0]);
          i += m[0].length;
          continue;
        }
      }
      const lit = line.slice(i).match(/^(?:true|false|null)\b/);
      if (lit) {
        pushCodeToken(out, "keyword", lit[0]);
        i += lit[0].length;
        continue;
      }
      pushCodeToken(out, "plain", ch);
      i++;
    }
    return out;
  }

  const isShell = l === "sh" || l === "bash" || l === "zsh" || l === "shell";
  const allowHashComment =
    isShell || l === "py" || l === "python" || l === "yaml" || l === "yml" || l === "toml" || l === "";
  const allowDashComment = l === "sql";

  while (i < line.length) {
    const ch = line[i]!;

    // Comments
    if (line.startsWith("//", i)) {
      pushCodeToken(out, "comment", line.slice(i));
      break;
    }
    if (allowDashComment && line.startsWith("--", i)) {
      pushCodeToken(out, "comment", line.slice(i));
      break;
    }
    if (ch === "#" && allowHashComment && (i === 0 || /\s/.test(line[i - 1]!))) {
      pushCodeToken(out, "comment", line.slice(i));
      break;
    }

    // Strings
    if (ch === '"' || ch === "'" || ch === "`") {
      const end = readQuoted(line, i);
      pushCodeToken(out, "string", line.slice(i, end));
      i = end;
      continue;
    }

    // Shell flags
    if (isShell && ch === "-" && (i === 0 || /\s/.test(line[i - 1]!))) {
      const flag = line.slice(i).match(/^--?[A-Za-z0-9_-]+/);
      if (flag) {
        pushCodeToken(out, "flag", flag[0]);
        i += flag[0].length;
        continue;
      }
    }

    // Numbers
    if (/\d/.test(ch) && (i === 0 || !/[A-Za-z0-9_]/.test(line[i - 1]!))) {
      const num = line.slice(i).match(/^(?:0x[0-9a-fA-F]+|\d+(?:\.\d+)?)/);
      if (num) {
        pushCodeToken(out, "number", num[0]);
        i += num[0].length;
        continue;
      }
    }

    // Identifiers / keywords / PascalCase types
    if (/[A-Za-z_]/.test(ch)) {
      const ident = line.slice(i).match(/^[A-Za-z_][A-Za-z0-9_]*/)!;
      const word = ident[0];
      if (isShell ? SHELL_KEYWORDS.has(word) : CODE_KEYWORDS.has(word)) {
        pushCodeToken(out, "keyword", word);
      } else if (!isShell && /^[A-Z][A-Za-z0-9_]*$/.test(word) && word.length > 1) {
        pushCodeToken(out, "type", word);
      } else {
        pushCodeToken(out, "plain", word);
      }
      i += word.length;
      continue;
    }

    pushCodeToken(out, "plain", ch);
    i++;
  }

  return out;
}

function alignCell(text: string, width: number, align: TextAlign): string {
  const clipped = text.length > width ? text.slice(0, width) : text;
  const pad = width - clipped.length;
  if (pad <= 0) return clipped;
  if (align === "right") return " ".repeat(pad) + clipped;
  if (align === "center") {
    const left = Math.floor(pad / 2);
    return " ".repeat(left) + clipped + " ".repeat(pad - left);
  }
  return clipped + " ".repeat(pad);
}

/**
 * Lays out a GFM Markdown table so total width strictly fits within maxWidth.
 */
export function layoutMarkdownTable(
  headers: string[],
  alignments: TextAlign[],
  rows: string[][],
  maxWidth: number,
): MarkdownTableLayout {
  const cols = headers.length;
  if (cols === 0) {
    return { colWidths: [], headerLines: [], separatorLine: "", bodyRows: [] };
  }

  const budget = Math.max(20, maxWidth);
  const sepOverhead = Math.max(0, cols - 1) * 3 + 2; // " │ " between cols + 2 outer pad
  const usable = Math.max(cols, budget - sepOverhead);

  const natural = headers.map((h, c) => {
    let w = h.length;
    for (const r of rows) {
      const len = (r[c] ?? "").length;
      if (len > w) w = len;
    }
    return Math.max(3, w);
  });

  const colWidths = [...natural];
  const minCol = usable >= cols * 4 ? 4 : 1;
  let total = colWidths.reduce((a, b) => a + b, 0);
  while (total > usable) {
    let widestIdx = 0;
    for (let c = 1; c < cols; c++) {
      if (colWidths[c]! > colWidths[widestIdx]!) widestIdx = c;
    }
    if (colWidths[widestIdx]! <= minCol) break;
    colWidths[widestIdx] = colWidths[widestIdx]! - 1;
    total--;
  }

  const formatRow = (cells: string[]): string[] => {
    const wrappedCols = cells.map((cell, c) => wrapText(cell, Math.max(1, colWidths[c]!)));
    const height = Math.max(1, ...wrappedCols.map((wc) => wc.length));
    const lines: string[] = [];
    for (let r = 0; r < height; r++) {
      const parts: string[] = [];
      for (let c = 0; c < cols; c++) {
        parts.push(alignCell(wrappedCols[c]![r] ?? "", colWidths[c]!, alignments[c] ?? "left"));
      }
      lines.push(` ${parts.join(" │ ")} `);
    }
    return lines;
  };

  const separatorLine = ` ${colWidths.map((w) => "─".repeat(w)).join("─┼─")} `;
  const headerLines = formatRow(headers);
  const bodyRows = rows.map((row) => formatRow(row));

  return { colWidths, headerLines, separatorLine, bodyRows };
}

/**
 * Pretty-prints JSON or wraps plain text for crisp structured previews.
 */
export function formatJsonPreview(raw: string, maxWidth: number, maxLines: number): string[] {
  const safeW = Math.max(12, maxWidth);
  const safeLines = Math.max(1, maxLines);
  let lines: string[];
  try {
    const parsed: unknown = JSON.parse(raw);
    lines = wrapText(JSON.stringify(parsed, null, 2), safeW);
  } catch {
    lines = wrapText(raw, safeW);
  }
  if (lines.length <= safeLines) return lines;
  const shown = lines.slice(0, Math.max(1, safeLines - 1));
  const extra = lines.length - shown.length;
  shown.push(`… (+${extra} more line${extra === 1 ? "" : "s"})`);
  return shown;
}

/**
 * Estimates total rendered terminal rows for a Markdown string at availableWidth.
 */
export function estimateMarkdownRows(text: string, availableWidth: number): number {
  const availW = Math.max(24, availableWidth);
  const proseW = proseMeasure(availW);
  const blocks = parseMarkdownBlocks(text);
  if (blocks.length === 0) return 1;

  let rows = 0;
  for (let b = 0; b < blocks.length; b++) {
    const block = blocks[b]!;
    if (b > 0) rows += 1; // inter-block spacing
    switch (block.kind) {
      case "heading": {
        rows += wrapText(block.text, proseW).length + (block.level === 1 ? 1 : 0);
        break;
      }
      case "paragraph": {
        for (const ln of block.lines) {
          rows += wrapText(ln, proseW).length;
        }
        break;
      }
      case "blockquote": {
        const qW = Math.max(12, proseW - 2);
        for (const ln of block.lines) {
          rows += wrapText(ln, qW).length;
        }
        break;
      }
      case "list": {
        for (const item of block.items) {
          const markerLen = item.ordered ? String(item.number ?? 1).length + 2 : 2;
          const gutterW = item.indent * 2 + markerLen;
          rows += wrapText(item.text, Math.max(10, proseW - gutterW)).length;
        }
        break;
      }
      case "code": {
        const hasHeader = Boolean(block.lang || block.unclosed);
        const showGutter = block.lines.length >= 2 && availW >= 48 && block.lang.toLowerCase() !== "diff" && block.lang.toLowerCase() !== "patch";
        const gutterW = showGutter ? String(block.lines.length).length + 3 : 0;
        const innerCodeW = Math.max(12, availW - 4 - gutterW);
        let codeRows = 0;
        for (const ln of block.lines) {
          codeRows += wrapText(ln, innerCodeW).length;
        }
        rows += 2 + (hasHeader ? 1 : 0) + Math.max(1, codeRows);
        break;
      }
      case "table": {
        const layout = layoutMarkdownTable(block.headers, block.alignments, block.rows, availW);
        rows += layout.headerLines.length + 1 + layout.bodyRows.reduce((a, r) => a + r.length, 0);
        break;
      }
      case "hr": {
        rows += 1;
        break;
      }
    }
  }
  return Math.max(1, rows);
}
