#!/usr/bin/env bash
set -euo pipefail

TARBALL=""
for cand in \
  "dist/aid-0.2.0-linux-amd64.tar.gz" \
  "${TEST_SRCDIR:-}/_main/dist/aid-0.2.0-linux-amd64.tar.gz"; do
  if [[ -f "$cand" ]]; then
    TARBALL="$cand"
    break
  fi
done
if [[ -z "$TARBALL" ]]; then
  echo "package tarball not found" >&2
  exit 1
fi

OUT="${TEST_TMPDIR:-/tmp}/aid-pkg-verify"
rm -rf "$OUT"
mkdir -p "$OUT"
tar -xzf "$TARBALL" -C "$OUT"

for rel in \
  "bin/aidd" \
  "bin/aid" \
  "share/aid/node/bin/node" \
  "share/aid/systemd/aid.service" \
  "share/aid/config.sample.yaml" \
  "share/aid/tui/package.json" \
  "share/aid/tui/dist/index.js" \
  "share/aid/evals/suites/tool-repair-v1.yaml" \
  "share/aid/evals/cassettes/xml-tool-repair.jsonl"; do
  if [[ ! -f "$OUT/$rel" ]]; then
    echo "missing packaged file: $rel" >&2
    exit 1
  fi
done

if [[ ! -e "$OUT/share/aid/tui/node_modules/ink" ]]; then
  echo "missing packaged node_modules/ink" >&2
  exit 1
fi
if [[ ! -e "$OUT/share/aid/tui/node_modules/react" ]]; then
  echo "missing packaged node_modules/react" >&2
  exit 1
fi

# Verify every symlink is relative and resolves inside $OUT.
OUT_REAL="$(cd -P "$OUT" && pwd)"
while IFS= read -r -d '' link; do
  target="$(readlink "$link")"
  if [[ "$target" == /* ]]; then
    echo "absolute symlink inside tarball: $link -> $target" >&2
    exit 1
  fi
  if [[ ! -e "$link" ]]; then
    echo "broken symlink inside tarball: $link -> $target" >&2
    exit 1
  fi
  resolved_dir="$(cd -P "$(dirname "$link")" && cd -P "$(dirname "$target")" && pwd)"
  case "$resolved_dir/" in
    "$OUT_REAL/"*) ;;
    *)
      echo "symlink escapes package root: $link -> $target ($resolved_dir)" >&2
      exit 1
      ;;
  esac
done < <(find "$OUT" -type l -print0)

test -x "$OUT/bin/aid"
test -x "$OUT/bin/aidd"
test -x "$OUT/share/aid/node/bin/node"

ver="$("$OUT/bin/aidd" version)"
echo "verified package: $ver"
test "$ver" = "aidd 0.2.0"

# Verify invoking aid via symlink with minimal PATH (no system Node)
SYM_BIN="${TEST_TMPDIR:-/tmp}/aid-pkg-symbin"
rm -rf "$SYM_BIN"
mkdir -p "$SYM_BIN"
ln -sf "$OUT/bin/aid" "$SYM_BIN/aid"

sym_ver="$(PATH="/usr/bin:/bin" "$SYM_BIN/aid" version)"
test "$sym_ver" = "aidd 0.2.0"
PATH="/usr/bin:/bin" "$SYM_BIN/aid" --help | grep -q "usage: aid"

import_out="$(PATH="/usr/bin:/bin" "$OUT/share/aid/node/bin/node" -e "import('$OUT/share/aid/tui/dist/views/App.js').then(() => console.log('TUI_IMPORT_OK'))")"
test "$import_out" = "TUI_IMPORT_OK"
echo "verified self-contained TUI import with bundled Node"
