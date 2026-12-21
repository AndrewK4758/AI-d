import { Box, Text } from "ink";
import React from "react";
import { palette } from "./theme.js";

interface Block {
  kind: "prose" | "code";
  lang?: string;
  lines: string[];
}

function splitBlocks(markdown: string): Block[] {
  const rawLines = markdown.split("\n");
  const blocks: Block[] = [];
  let inCode = false;
  let lang = "";
  let buf: string[] = [];

  const flush = (kind: "prose" | "code") => {
    if (buf.length > 0) {
      blocks.push({ kind, lang: kind === "code" ? lang : undefined, lines: buf });
      buf = [];
    }
  };

  for (const line of rawLines) {
    const fence = line.match(/^```(\S*)\s*$/);
    if (fence) {
      if (!inCode) {
        flush("prose");
        inCode = true;
        lang = fence[1] ?? "";
      } else {
        flush("code");
        inCode = false;
        lang = "";
      }
      continue;
    }
    buf.push(line);
  }
  flush(inCode ? "code" : "prose");
  return blocks;
}

function renderInline(line: string, keyPrefix: string): React.ReactNode[] {
  const nodes: React.ReactNode[] = [];
  const pattern = /(`[^`]+`|\*\*[^*]+\*\*)/g;
  let lastIdx = 0;
  let match: RegExpExecArray | null;
  let part = 0;
  while ((match = pattern.exec(line)) !== null) {
    if (match.index > lastIdx) {
      nodes.push(line.slice(lastIdx, match.index));
    }
    const token = match[0];
    if (token.startsWith("`") && token.endsWith("`")) {
      nodes.push(
        <Text key={`${keyPrefix}-c-${part}`} color={palette.accent} backgroundColor={palette.pillBg}>
          {token.slice(1, -1)}
        </Text>,
      );
    } else if (token.startsWith("**") && token.endsWith("**")) {
      nodes.push(
        <Text key={`${keyPrefix}-b-${part}`} bold color={palette.text}>
          {token.slice(2, -2)}
        </Text>,
      );
    }
    lastIdx = match.index + token.length;
    part++;
  }
  if (lastIdx < line.length) {
    nodes.push(line.slice(lastIdx));
  }
  return nodes;
}

export function MarkdownText({
  text,
  baseColor = palette.text,
}: {
  text: string;
  baseColor?: string;
}): React.ReactElement {
  const blocks = splitBlocks(text);
  return (
    <Box flexDirection="column">
      {blocks.map((block, bIdx) => {
        if (block.kind === "code") {
          return (
            <Box
              key={`cb-${bIdx}`}
              flexDirection="column"
              borderStyle="round"
              borderColor={palette.border}
              paddingX={1}
            >
              {block.lang && (
                <Text color={palette.muted} bold>
                  {block.lang}
                </Text>
              )}
              {block.lines.map((line, lIdx) => (
                <Text key={`cl-${bIdx}-${lIdx}`} color={palette.accent}>
                  {line || " "}
                </Text>
              ))}
            </Box>
          );
        }

        return (
          <Box key={`pr-${bIdx}`} flexDirection="column">
            {block.lines.map((line, lIdx) => {
              const heading = line.match(/^(#{1,3})\s+(.*)$/);
              if (heading) {
                return (
                  <Text key={`ln-${bIdx}-${lIdx}`} bold color={palette.accent}>
                    {heading[2]}
                  </Text>
                );
              }
              const bullet = line.match(/^(\s*)[-*]\s+(.*)$/);
              if (bullet) {
                return (
                  <Text key={`ln-${bIdx}-${lIdx}`} color={baseColor}>
                    {bullet[1]}
                    <Text color={palette.accent}>• </Text>
                    {renderInline(bullet[2] ?? "", `${bIdx}-${lIdx}`)}
                  </Text>
                );
              }
              return (
                <Text key={`ln-${bIdx}-${lIdx}`} color={baseColor}>
                  {line ? renderInline(line, `${bIdx}-${lIdx}`) : " "}
                </Text>
              );
            })}
          </Box>
        );
      })}
    </Box>
  );
}
