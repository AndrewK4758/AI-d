import { Box, Text } from "ink";
import React from "react";
import {
  layoutMarkdownTable,
  parseInlineTokens,
  parseMarkdownBlocks,
  proseMeasure,
  tokenizeCodeLine,
  wrapInlineTokens,
  wrapText,
  type CodeToken,
  type CodeTokenKind,
  type InlineToken,
  type ListItem,
} from "./textFormat.js";
import { useTheme, type ThemePalette } from "./theme.js";

function codeTokenColor(kind: CodeTokenKind, th: ThemePalette): string {
  switch (kind) {
    case "keyword":
      return th.violet;
    case "string":
      return th.emerald;
    case "comment":
      return th.muted;
    case "number":
      return th.amber;
    case "type":
      return th.accent;
    case "flag":
      return th.gold;
    case "diff_add":
      return th.success;
    case "diff_del":
      return th.error;
    case "diff_hunk":
      return th.info;
    default:
      return th.text;
  }
}

function renderTokensInline(
  tokens: InlineToken[],
  keyPrefix: string,
  th: ThemePalette,
  fg: string,
  opts?: { forceBold?: boolean; forceItalic?: boolean; forceStrike?: boolean },
): React.ReactNode[] {
  return tokens.map((tok, idx) => {
    const key = `${keyPrefix}-${idx}`;
    switch (tok.kind) {
      case "code":
        return (
          <Text key={key} color={th.accent} backgroundColor={th.pillBg}>
            {tok.text}
          </Text>
        );
      case "bold":
        return (
          <Text
            key={key}
            bold
            italic={opts?.forceItalic}
            strikethrough={opts?.forceStrike}
            color={opts?.forceBold ? fg : th.text}
          >
            {tok.text}
          </Text>
        );
      case "italic":
        return (
          <Text
            key={key}
            bold={opts?.forceBold}
            italic
            strikethrough={opts?.forceStrike}
            color={fg}
          >
            {tok.text}
          </Text>
        );
      case "bold_italic":
        return (
          <Text
            key={key}
            bold
            italic
            strikethrough={opts?.forceStrike}
            color={opts?.forceBold ? fg : th.text}
          >
            {tok.text}
          </Text>
        );
      case "strike":
        return (
          <Text key={key} strikethrough color={th.muted}>
            {tok.text}
          </Text>
        );
      case "link":
        return (
          <Text key={key}>
            <Text underline color={th.info}>
              {tok.label}
            </Text>
            {tok.label !== tok.url ? (
              <Text color={th.readOnly}>{` (${tok.url})`}</Text>
            ) : null}
          </Text>
        );
      default:
        return (
          <Text
            key={key}
            bold={opts?.forceBold}
            italic={opts?.forceItalic}
            strikethrough={opts?.forceStrike}
            color={fg}
          >
            {tok.text}
          </Text>
        );
    }
  });
}

function unorderedMarker(indent: number): string {
  if (indent <= 0) return "• ";
  if (indent === 1) return "◦ ";
  return "▪ ";
}

function listMarkerMeta(item: ListItem, th: ThemePalette): {
  text: string;
  color: string;
  width: number;
} {
  const indentPad = "  ".repeat(item.indent);
  if (typeof item.checked === "boolean") {
    const mark = item.checked ? "✓ " : "○ ";
    return {
      text: `${indentPad}${mark}`,
      color: item.checked ? th.success : th.muted,
      width: indentPad.length + 2,
    };
  }
  if (item.ordered) {
    const mark = `${item.number ?? 1}. `;
    return {
      text: `${indentPad}${mark}`,
      color: th.gold,
      width: indentPad.length + mark.length,
    };
  }
  const mark = unorderedMarker(item.indent);
  return {
    text: `${indentPad}${mark}`,
    color: th.accent,
    width: indentPad.length + 2,
  };
}

function wrapCodeTokens(tokens: CodeToken[], maxWidth: number): Array<{ tokens: CodeToken[]; len: number }> {
  const safeW = Math.max(8, maxWidth);
  const lines: Array<{ tokens: CodeToken[]; len: number }> = [];
  let cur: CodeToken[] = [];
  let curLen = 0;

  const pushSeg = (kind: CodeTokenKind, text: string) => {
    const prev = cur[cur.length - 1];
    if (prev && prev.kind === kind) prev.text += text;
    else cur.push({ kind, text });
    curLen += text.length;
  };

  for (const tok of tokens) {
    let rem = tok.text;
    while (rem.length > 0) {
      const space = safeW - curLen;
      if (space <= 0) {
        lines.push({ tokens: cur, len: curLen });
        cur = [];
        curLen = 0;
        continue;
      }
      if (rem.length <= space) {
        pushSeg(tok.kind, rem);
        rem = "";
      } else {
        pushSeg(tok.kind, rem.slice(0, space));
        rem = rem.slice(space);
        lines.push({ tokens: cur, len: curLen });
        cur = [];
        curLen = 0;
      }
    }
  }
  if (cur.length > 0 || lines.length === 0) {
    lines.push({ tokens: cur, len: curLen });
  }
  return lines;
}

const STANDALONE_BOLD_RE = /^\*\*[^*]+\*\*:?$/;

function startsWithBoldLead(text: string): boolean {
  return /^\*\*[^*]+\*\*/.test(text.trim());
}

/**
 * Renders Markdown into an array of EXACT 1-row React elements so virtualized
 * transcripts can slice by row without Yoga/Ink Flexbox height collapse or overlap.
 */
export function renderMarkdownLines(
  text: string,
  maxWidth: number,
  th: ThemePalette,
  baseColor?: string,
  compact = false,
  keyPrefix = "md",
): React.ReactElement[] {
  const fg = baseColor ?? th.text;
  const availW = Math.max(24, maxWidth);
  const proseW = proseMeasure(availW);
  const blocks = parseMarkdownBlocks(text);
  const out: React.ReactElement[] = [];
  let rowSeq = 0;
  const pushBlank = () => {
    out.push(<Text key={`${keyPrefix}-sp-${rowSeq++}`}> </Text>);
  };

  for (let bIdx = 0; bIdx < blocks.length; bIdx++) {
    const block = blocks[bIdx]!;
    if (bIdx > 0 && !compact) {
      pushBlank();
    }

    if (block.kind === "heading") {
      const color =
        block.level <= 2 ? th.gold : block.level === 3 ? th.teal : th.subtext;
      const wrapped = wrapInlineTokens(parseInlineTokens(block.text), proseW);
      for (let lIdx = 0; lIdx < wrapped.length; lIdx++) {
        out.push(
          <Text key={`${keyPrefix}-h-${bIdx}-${lIdx}`} bold color={color}>
            {renderTokensInline(wrapped[lIdx]!, `${keyPrefix}-ht-${bIdx}-${lIdx}`, th, color, {
              forceBold: true,
            })}
          </Text>,
        );
      }
      if (block.level === 1) {
        const ruleLen = Math.min(proseW, Math.max(8, block.text.length));
        out.push(
          <Text key={`${keyPrefix}-hu-${bIdx}`} color={th.border}>
            {"─".repeat(ruleLen)}
          </Text>,
        );
      }
      continue;
    }

    if (block.kind === "hr") {
      out.push(
        <Text key={`${keyPrefix}-hr-${bIdx}`} color={th.border}>
          {"─".repeat(proseW)}
        </Text>,
      );
      continue;
    }

    if (block.kind === "blockquote") {
      const qW = Math.max(12, proseW - 2);
      for (let lIdx = 0; lIdx < block.lines.length; lIdx++) {
        const line = block.lines[lIdx]!;
        if (!line) {
          out.push(
            <Text key={`${keyPrefix}-bq-${bIdx}-${lIdx}`}>
              <Text color={th.teal}>{"│ "}</Text>
            </Text>,
          );
          continue;
        }
        const wrapped = wrapInlineTokens(parseInlineTokens(line), qW);
        for (let sIdx = 0; sIdx < wrapped.length; sIdx++) {
          out.push(
            <Text key={`${keyPrefix}-bq-${bIdx}-${lIdx}-${sIdx}`}>
              <Text color={th.teal}>{"│ "}</Text>
              {renderTokensInline(
                wrapped[sIdx]!,
                `${keyPrefix}-bqt-${bIdx}-${lIdx}-${sIdx}`,
                th,
                th.subtext,
                { forceItalic: true },
              )}
            </Text>,
          );
        }
      }
      continue;
    }

    if (block.kind === "list") {
      const wrappedItems = block.items.map((item) => {
        const marker = listMarkerMeta(item, th);
        const contentW = Math.max(10, proseW - marker.width);
        const wrapped = wrapInlineTokens(parseInlineTokens(item.text), contentW);
        return { item, marker, wrapped };
      });
      for (let iIdx = 0; iIdx < wrappedItems.length; iIdx++) {
        const { item, marker, wrapped } = wrappedItems[iIdx]!;
        if (iIdx > 0 && !compact) {
          const prev = wrappedItems[iIdx - 1]!;
          const needsGap =
            prev.wrapped.length >= 2 ||
            wrapped.length >= 2 ||
            prev.item.text.length >= 55 ||
            item.text.length >= 55 ||
            startsWithBoldLead(prev.item.text) ||
            startsWithBoldLead(item.text);
          if (needsGap) pushBlank();
        }
        const textColor = item.checked ? th.muted : fg;
        const contPad = " ".repeat(marker.width);
        for (let sIdx = 0; sIdx < wrapped.length; sIdx++) {
          out.push(
            <Text key={`${keyPrefix}-li-${bIdx}-${iIdx}-${sIdx}`}>
              {sIdx === 0 ? (
                <Text color={marker.color}>{marker.text}</Text>
              ) : (
                <Text color={th.muted}>{contPad}</Text>
              )}
              {renderTokensInline(
                wrapped[sIdx]!,
                `${keyPrefix}-lit-${bIdx}-${iIdx}-${sIdx}`,
                th,
                textColor,
                { forceStrike: item.checked === true },
              )}
            </Text>,
          );
        }
      }
      continue;
    }

    if (block.kind === "code") {
      const langLower = block.lang.trim().toLowerCase();
      const isDiff = langLower === "diff" || langLower === "patch";
      const codeBoxW = Math.max(24, availW);
      const innerW = codeBoxW - 4; // "│ " + content + " │"
      const showGutter = block.lines.length >= 2 && availW >= 48 && !isDiff;
      const lineNumWidth = String(block.lines.length).length;
      const gutterW = showGutter ? lineNumWidth + 3 : 0;
      const codeContentW = Math.max(8, innerW - gutterW);

      const headerLabel = block.lang || (block.unclosed ? "code" : "");
      const streamTag = block.unclosed ? " streaming…" : "";
      if (headerLabel) {
        const prefixLen = 3 + headerLabel.length + streamTag.length + 1; // "╭─ " + label + " "
        const fill = Math.max(0, codeBoxW - prefixLen - 1);
        out.push(
          <Text key={`${keyPrefix}-ctop-${bIdx}`}>
            <Text color={th.border}>{"╭─ "}</Text>
            <Text color={th.gold} bold>
              {headerLabel}
            </Text>
            {streamTag ? <Text color={th.readOnly}>{streamTag}</Text> : null}
            <Text color={th.border}>{` ${"─".repeat(fill)}╮`}</Text>
          </Text>,
        );
      } else {
        out.push(
          <Text key={`${keyPrefix}-ctop-${bIdx}`} color={th.border}>
            {`╭${"─".repeat(Math.max(0, codeBoxW - 2))}╮`}
          </Text>,
        );
      }

      const rawLines = block.lines.length === 0 ? [""] : block.lines;
      for (let lIdx = 0; lIdx < rawLines.length; lIdx++) {
        const line = rawLines[lIdx]!;
        const tokens = tokenizeCodeLine(line, block.lang);
        const wrapped = wrapCodeTokens(tokens, codeContentW);
        for (let sIdx = 0; sIdx < wrapped.length; sIdx++) {
          const seg = wrapped[sIdx]!;
          const padRight = " ".repeat(Math.max(0, codeContentW - seg.len));
          const gutter = showGutter
            ? sIdx === 0
              ? `${String(lIdx + 1).padStart(lineNumWidth, " ")} │ `
              : `${" ".repeat(lineNumWidth)} │ `
            : "";
          out.push(
            <Text key={`${keyPrefix}-cl-${bIdx}-${lIdx}-${sIdx}`}>
              <Text color={th.border}>{"│ "}</Text>
              {showGutter && <Text color={th.muted}>{gutter}</Text>}
              {seg.tokens.map((tok, tIdx) => (
                <Text
                  key={`${keyPrefix}-tk-${bIdx}-${lIdx}-${sIdx}-${tIdx}`}
                  color={codeTokenColor(tok.kind, th)}
                >
                  {tok.text}
                </Text>
              ))}
              {padRight}
              <Text color={th.border}>{" │"}</Text>
            </Text>,
          );
        }
      }

      out.push(
        <Text key={`${keyPrefix}-cbot-${bIdx}`} color={th.border}>
          {`╰${"─".repeat(Math.max(0, codeBoxW - 2))}╯`}
        </Text>,
      );
      continue;
    }

    if (block.kind === "table") {
      const layout = layoutMarkdownTable(
        block.headers,
        block.alignments,
        block.rows,
        availW,
      );
      for (let hIdx = 0; hIdx < layout.headerLines.length; hIdx++) {
        out.push(
          <Text key={`${keyPrefix}-th-${bIdx}-${hIdx}`} bold color={th.gold}>
            {layout.headerLines[hIdx]}
          </Text>,
        );
      }
      out.push(
        <Text key={`${keyPrefix}-ts-${bIdx}`} color={th.border}>
          {layout.separatorLine}
        </Text>,
      );
      for (let rIdx = 0; rIdx < layout.bodyRows.length; rIdx++) {
        const rowLines = layout.bodyRows[rIdx]!;
        const rowColor = rIdx % 2 === 0 ? th.text : th.subtext;
        for (let subIdx = 0; subIdx < rowLines.length; subIdx++) {
          out.push(
            <Text key={`${keyPrefix}-td-${bIdx}-${rIdx}-${subIdx}`} color={rowColor}>
              {rowLines[subIdx]}
            </Text>,
          );
        }
      }
      continue;
    }

    // Paragraph (preserve line breaks + add breathing room around standalone bold section headers)
    for (let lIdx = 0; lIdx < block.lines.length; lIdx++) {
      const line = block.lines[lIdx]!;
      const isBoldHeader = STANDALONE_BOLD_RE.test(line.trim());
      if (lIdx > 0 && !compact && isBoldHeader) {
        pushBlank();
      }
      const wrapped = wrapInlineTokens(parseInlineTokens(line), proseW);
      const lineColor = isBoldHeader ? th.gold : fg;
      for (let sIdx = 0; sIdx < wrapped.length; sIdx++) {
        out.push(
          <Text key={`${keyPrefix}-p-${bIdx}-${lIdx}-${sIdx}`}>
            {renderTokensInline(
              wrapped[sIdx]!,
              `${keyPrefix}-pt-${bIdx}-${lIdx}-${sIdx}`,
              th,
              lineColor,
              isBoldHeader ? { forceBold: true } : undefined,
            )}
          </Text>,
        );
      }
      if (isBoldHeader && lIdx + 1 < block.lines.length && !compact) {
        pushBlank();
      }
    }
  }

  // Fallback for plain empty input
  if (out.length === 0) {
    for (const ln of wrapText(text, proseW)) {
      out.push(
        <Text key={`${keyPrefix}-e-${rowSeq++}`} color={fg}>
          {ln || " "}
        </Text>,
      );
    }
  }

  return out;
}

export function MarkdownText({
  text,
  baseColor,
  maxWidth = 88,
  compact = false,
}: {
  text: string;
  baseColor?: string;
  maxWidth?: number;
  compact?: boolean;
}): React.ReactElement {
  const th = useTheme();
  const availW = Math.max(24, maxWidth);
  const lines = renderMarkdownLines(text, availW, th, baseColor, compact);
  return (
    <Box flexDirection="column" width={availW}>
      {lines.map((el, i) => (
        <React.Fragment key={i}>{el}</React.Fragment>
      ))}
    </Box>
  );
}
