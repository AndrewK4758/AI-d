#!/usr/bin/env bash
set -euo pipefail

TARBALL=""
for cand in \
  "dist/aid-0.1.0-linux-amd64.tar.gz" \
  "${TEST_SRCDIR:-}/_main/dist/aid-0.1.0-linux-amd64.tar.gz"; do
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
  "share/aid/systemd/aid.service" \
  "share/aid/config.sample.yaml" \
  "share/aid/tui/package.json" \
  "share/aid/evals/suites/tool-repair-v1.yaml" \
  "share/aid/evals/cassettes/xml-tool-repair.jsonl"; do
  if [[ ! -f "$OUT/$rel" ]]; then
    echo "missing packaged file: $rel" >&2
    exit 1
  fi
done

test -x "$OUT/bin/aid"
test -x "$OUT/bin/aidd"
ver="$("$OUT/bin/aidd" version)"
echo "verified package: $ver"
test "$ver" = "aidd 0.1.0"
