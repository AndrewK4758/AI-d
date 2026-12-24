#!/usr/bin/env bash
set -euo pipefail

TARBALL=""
INSTALLER=""
for cand in \
  "dist/aid-0.1.1-linux-amd64.tar.gz" \
  "${TEST_SRCDIR:-}/_main/dist/aid-0.1.1-linux-amd64.tar.gz"; do
  if [[ -f "$cand" ]]; then
    TARBALL="$cand"
    break
  fi
done
for cand in \
  "install.sh" \
  "${TEST_SRCDIR:-}/_main/install.sh"; do
  if [[ -f "$cand" ]]; then
    INSTALLER="$cand"
    break
  fi
done

if [[ -z "$TARBALL" || -z "$INSTALLER" ]]; then
  echo "missing tarball or install.sh in test runfiles" >&2
  exit 1
fi

WORK="${TEST_TMPDIR:-/tmp}/aid-install-test"
SERVE="${WORK}/serve"
INST="${WORK}/opt/aid"
BIN="${WORK}/bin"
CFG="${WORK}/cfg"
rm -rf "$WORK"
mkdir -p "$SERVE"

cp "$TARBALL" "${SERVE}/aid-0.1.1-linux-amd64.tar.gz"
(cd "$SERVE" && sha256sum aid-0.1.1-linux-amd64.tar.gz > SHA256SUMS.txt)

# 1. Clean offline install
AID_DOWNLOAD_BASE_URL="file://${SERVE}" bash "$INSTALLER" \
  --version v0.1.1 \
  --install-dir "$INST" \
  --bin-dir "$BIN" \
  --config-dir "$CFG"

test -L "${BIN}/aid"
test -L "${BIN}/aidd"
test -f "${CFG}/config.yaml"

ver="$(PATH="/usr/bin:/bin" "${BIN}/aid" version)"
test "$ver" = "aidd 0.1.1"
PATH="/usr/bin:/bin" "${BIN}/aid" --help | grep -q "usage: aid"

import_out="$(PATH="/usr/bin:/bin" "${INST}/share/aid/node/bin/node" -e "import('${INST}/share/aid/tui/dist/views/App.js').then(() => console.log('INSTALL_TUI_OK'))")"
test "$import_out" = "INSTALL_TUI_OK"

# 2. Upgrade preserves existing config.yaml
echo "# keep-this-user-config" >> "${CFG}/config.yaml"
AID_DOWNLOAD_BASE_URL="file://${SERVE}" bash "$INSTALLER" \
  --version v0.1.1 \
  --install-dir "$INST" \
  --bin-dir "$BIN" \
  --config-dir "$CFG"
grep -q "keep-this-user-config" "${CFG}/config.yaml"

# 3. Corrupted checksum fails closed
echo "0000000000000000000000000000000000000000000000000000000000000000  aid-0.1.1-linux-amd64.tar.gz" > "${SERVE}/SHA256SUMS.txt"
if AID_DOWNLOAD_BASE_URL="file://${SERVE}" bash "$INSTALLER" \
  --version v0.1.1 \
  --install-dir "${WORK}/opt-bad/aid" \
  --bin-dir "${WORK}/bin-bad" \
  --config-dir "${WORK}/cfg-bad" 2>/dev/null; then
  echo "expected install.sh to reject mismatched SHA-256 checksum" >&2
  exit 1
fi

echo "install_test passed"
