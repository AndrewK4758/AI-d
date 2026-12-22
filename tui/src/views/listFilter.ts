function isWordOrHumpStart(text: string, idx: number): boolean {
  if (idx === 0) return true;
  const ch = text[idx] ?? "";
  const prev = text[idx - 1] ?? "";
  if (prev === " " || prev === "_" || prev === "-" || prev === "/" || prev === "." || prev === ":") {
    return true;
  }
  return ch >= "A" && ch <= "Z" && prev >= "a" && prev <= "z";
}

function matchCamelHumps(text: string, query: string): { jumps: number } | null {
  const tLow = text.toLowerCase();
  const qLow = query.toLowerCase();
  let ti = 0;
  let jumps = 0;
  let lastMatch = -1;

  for (let qi = 0; qi < qLow.length; qi++) {
    const qc = qLow[qi]!;
    if (qc === " ") {
      // Space signals that the next character should begin a new word/hump.
      while (ti < text.length && !isWordOrHumpStart(text, ti)) ti++;
      continue;
    }

    let found = -1;
    // Prefer continuing directly on the next character, then jumping to the next word/hump start.
    if (lastMatch !== -1 && lastMatch + 1 < tLow.length && tLow[lastMatch + 1] === qc) {
      found = lastMatch + 1;
    } else {
      for (let i = ti; i < tLow.length; i++) {
        if (tLow[i] === qc && isWordOrHumpStart(text, i)) {
          found = i;
          break;
        }
      }
    }
    if (found === -1) return null;
    if (lastMatch !== -1 && found > lastMatch + 1) jumps++;
    lastMatch = found;
    ti = found + 1;
  }
  return { jumps };
}

/**
 * Returns a rank tuple score (lower is better), or null if text does not match query.
 * - 0: case-insensitive prefix match
 * - 100 + jumps: CamelHumps match (or slash-delimited path segment CamelHumps)
 * - 1000: plain substring contains
 */
export function camelHumpsRank(text: string, query: string): number | null {
  const trimmed = query.trim();
  if (!trimmed) return 0;

  if (trimmed.includes("/")) {
    const qSegs = trimmed.split("/").filter(Boolean);
    const tSegs = text.split("/").filter(Boolean);
    if (qSegs.length === 0) return 0;
    let tIdx = 0;
    let totalJumps = 0;
    for (const qs of qSegs) {
      let matched = false;
      while (tIdx < tSegs.length) {
        const res = matchCamelHumps(tSegs[tIdx]!, qs);
        tIdx++;
        if (res) {
          totalJumps += res.jumps;
          matched = true;
          break;
        }
      }
      if (!matched) return null;
    }
    return 100 + totalJumps;
  }

  const tLow = text.toLowerCase();
  const qLow = trimmed.toLowerCase();
  if (tLow.startsWith(qLow)) return 0;

  const hump = matchCamelHumps(text, trimmed);
  if (hump) return 100 + hump.jumps;

  const cleanQ = qLow.replace(/\s+/g, " ");
  if (tLow.includes(cleanQ)) return 1000;
  return null;
}

/**
 * Filters and ranks items matching strictly against visible row text.
 * Ties and empty queries preserve original order.
 */
export function filterAndRank<T>(
  items: T[],
  query: string,
  getVisibleText: (item: T) => string,
): T[] {
  const trimmed = query.trim();
  if (!trimmed) return items;

  const ranked: Array<{ item: T; score: number; index: number }> = [];
  for (let i = 0; i < items.length; i++) {
    const item = items[i]!;
    const score = camelHumpsRank(getVisibleText(item), trimmed);
    if (score !== null) {
      ranked.push({ item, score, index: i });
    }
  }
  ranked.sort((a, b) => (a.score !== b.score ? a.score - b.score : a.index - b.index));
  return ranked.map((r) => r.item);
}
