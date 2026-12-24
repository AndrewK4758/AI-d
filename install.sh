#!/usr/bin/env bash
set -euo pipefail

REPO="AndrewK4758/AI-d"
FALLBACK_VERSION="v0.1.1"

VERSION="${AID_VERSION:-}"
INSTALL_DIR="${AID_INSTALL_DIR:-$HOME/.local/opt/aid}"
BIN_DIR="${AID_BIN_DIR:-$HOME/.local/bin}"
CONFIG_DIR="${AID_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/aid}"
DOWNLOAD_BASE_URL="${AID_DOWNLOAD_BASE_URL:-}"

die() {
  echo "aid install: $*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
usage: install.sh [options]

Options:
  --version <tag>       Release tag to install (default: latest release, fallback v0.1.1)
  --install-dir <dir>   Runtime install root (default: ~/.local/opt/aid)
  --bin-dir <dir>       Symlink directory for aid and aidd (default: ~/.local/bin)
  --config-dir <dir>    Config directory (default: $XDG_CONFIG_HOME/aid or ~/.config/aid)
  -h, --help            Show this help

Environment variables:
  AID_VERSION, AID_INSTALL_DIR, AID_BIN_DIR, AID_CONFIG_DIR, AID_DOWNLOAD_BASE_URL
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)
      [[ $# -ge 2 ]] || die "--version requires a value"
      VERSION="$2"
      shift 2
      ;;
    --version=*)
      VERSION="${1#*=}"
      shift
      ;;
    --install-dir)
      [[ $# -ge 2 ]] || die "--install-dir requires a value"
      INSTALL_DIR="$2"
      shift 2
      ;;
    --install-dir=*)
      INSTALL_DIR="${1#*=}"
      shift
      ;;
    --bin-dir)
      [[ $# -ge 2 ]] || die "--bin-dir requires a value"
      BIN_DIR="$2"
      shift 2
      ;;
    --bin-dir=*)
      BIN_DIR="${1#*=}"
      shift
      ;;
    --config-dir)
      [[ $# -ge 2 ]] || die "--config-dir requires a value"
      CONFIG_DIR="$2"
      shift 2
      ;;
    --config-dir=*)
      CONFIG_DIR="${1#*=}"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "unknown option '$1' (use --help for usage)"
      ;;
  esac
done

os_name="$(uname -s)"
case "$os_name" in
  Linux) ;;
  Darwin)
    die "prebuilt binaries are currently published for Linux amd64 only; on macOS build from source with 'bazel run //:aid'"
    ;;
  MINGW*|MSYS*|CYGWIN*)
    die "native Windows builds are not published yet; run inside WSL2 (Linux) or build from source"
    ;;
  *)
    die "unsupported OS: $os_name (prebuilt binaries are Linux amd64 only)"
    ;;
esac

arch_raw="$(uname -m)"
case "$arch_raw" in
  x86_64|amd64) ARCH="amd64" ;;
  *)
    die "unsupported architecture: $arch_raw (prebuilt binaries are linux-amd64 only; build from source with Bazel)"
    ;;
esac

command -v tar >/dev/null 2>&1 || die "tar is required"

download_file() {
  local url="$1" dest="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url" -o "$dest"
  elif command -v wget >/dev/null 2>&1; then
    if [[ "$url" == file://* ]]; then
      cp "${url#file://}" "$dest"
    else
      wget -qO "$dest" "$url"
    fi
  else
    die "curl or wget is required"
  fi
}

compute_sha256() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    die "sha256sum or shasum is required"
  fi
}

resolve_latest_version() {
  local api_url="https://api.github.com/repos/${REPO}/releases?per_page=1"
  local body=""
  if command -v curl >/dev/null 2>&1; then
    body="$(curl -fsSL -H "Accept: application/vnd.github+json" "$api_url" 2>/dev/null || true)"
  elif command -v wget >/dev/null 2>&1; then
    body="$(wget -qO- "$api_url" 2>/dev/null || true)"
  fi
  local tag=""
  tag="$(printf '%s' "$body" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 || true)"
  if [[ -n "$tag" ]]; then
    printf '%s' "$tag"
  else
    printf '%s' "$FALLBACK_VERSION"
  fi
}

if [[ -z "$VERSION" ]]; then
  VERSION="$(resolve_latest_version)"
fi
case "$VERSION" in
  v*) TAG="$VERSION"; VER_NUM="${VERSION#v}" ;;
  *)  TAG="v${VERSION}"; VER_NUM="$VERSION" ;;
esac

TARBALL="aid-${VER_NUM}-linux-${ARCH}.tar.gz"
if [[ -z "$DOWNLOAD_BASE_URL" ]]; then
  DOWNLOAD_BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"
fi
DOWNLOAD_BASE_URL="${DOWNLOAD_BASE_URL%/}"

TMP_DIR="$(mktemp -d)"
STAGE_DIR=""
cleanup() {
  rm -rf "$TMP_DIR"
  if [[ -n "$STAGE_DIR" && -d "$STAGE_DIR" ]]; then
    rm -rf "$STAGE_DIR"
  fi
}
trap cleanup EXIT

echo "Installing AI-d ${TAG} (linux-${ARCH})..."
download_file "${DOWNLOAD_BASE_URL}/${TARBALL}" "${TMP_DIR}/${TARBALL}"
download_file "${DOWNLOAD_BASE_URL}/SHA256SUMS.txt" "${TMP_DIR}/SHA256SUMS.txt"

expected_sha="$(awk -v name="$TARBALL" '$2 == name || $2 == "*" name {print $1; exit}' "${TMP_DIR}/SHA256SUMS.txt")"
if [[ -z "$expected_sha" ]]; then
  die "checksum entry for ${TARBALL} missing from SHA256SUMS.txt"
fi
actual_sha="$(compute_sha256 "${TMP_DIR}/${TARBALL}")"
if [[ "$actual_sha" != "$expected_sha" ]]; then
  die "SHA-256 mismatch for ${TARBALL}: expected ${expected_sha}, got ${actual_sha}"
fi
echo "Verified SHA-256 checksum for ${TARBALL}."

INSTALL_PARENT="$(dirname "$INSTALL_DIR")"
mkdir -p "$INSTALL_PARENT" "$BIN_DIR" "$CONFIG_DIR"
STAGE_DIR="$(mktemp -d "${INSTALL_PARENT}/.aid-stage.XXXXXX")"
tar -xzf "${TMP_DIR}/${TARBALL}" -C "$STAGE_DIR"

BACKUP_DIR=""
if [[ -e "$INSTALL_DIR" ]]; then
  BACKUP_DIR="${INSTALL_PARENT}/.aid-backup.$$"
  rm -rf "$BACKUP_DIR"
  mv "$INSTALL_DIR" "$BACKUP_DIR"
fi
if mv "$STAGE_DIR" "$INSTALL_DIR"; then
  STAGE_DIR=""
  if [[ -n "$BACKUP_DIR" ]]; then
    rm -rf "$BACKUP_DIR"
  fi
else
  if [[ -n "$BACKUP_DIR" ]]; then
    mv "$BACKUP_DIR" "$INSTALL_DIR"
  fi
  die "failed to move staged installation into ${INSTALL_DIR}"
fi

ln -sf "${INSTALL_DIR}/bin/aid" "${BIN_DIR}/aid"
ln -sf "${INSTALL_DIR}/bin/aidd" "${BIN_DIR}/aidd"

if [[ ! -f "${CONFIG_DIR}/config.yaml" && -f "${INSTALL_DIR}/share/aid/config.sample.yaml" ]]; then
  cp "${INSTALL_DIR}/share/aid/config.sample.yaml" "${CONFIG_DIR}/config.yaml"
  echo "Created starter config at ${CONFIG_DIR}/config.yaml"
fi

installed_ver="$("${BIN_DIR}/aidd" version)"
echo "Installed: ${installed_ver} -> ${INSTALL_DIR}"
echo "Binaries linked in: ${BIN_DIR}/aid, ${BIN_DIR}/aidd"

if [[ ! -x /usr/bin/bwrap ]]; then
  if grep -qi microsoft /proc/version 2>/dev/null; then
    echo "Note (WSL2): /usr/bin/bwrap not found. Install bubblewrap (sudo apt-get install -y bubblewrap) or set sandbox.mode: \"policy-only\" in ${CONFIG_DIR}/config.yaml."
  else
    echo "Note: /usr/bin/bwrap not found. Install bubblewrap for strict sandboxing or set sandbox.mode: \"policy-only\" in ${CONFIG_DIR}/config.yaml."
  fi
fi

case ":${PATH}:" in
  *":${BIN_DIR}:"*) ;;
  *)
    echo ""
    echo "Add ${BIN_DIR} to your PATH:"
    echo "  export PATH=\"${BIN_DIR}:\$PATH\""
    ;;
esac

echo ""
echo "Quick start:"
echo "  aid                      # Launch interactive TUI (auto-starts aidd)"
echo "  aid --workspace \$PWD     # Open current directory as workspace"
echo "  aid doctor               # Check daemon, SQLite, and sandbox status"
