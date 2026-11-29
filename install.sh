#!/bin/sh
set -eu

REPO="KonoLLo/WeClaw-Plus"
BINARY="weclaw"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
  darwin|linux) ;;
  *) echo "Unsupported OS: $OS" >&2; exit 1 ;;
esac

ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

FILENAME="WeClaw-Plus_${OS}_${ARCH}"
VERSION=$(curl -fsSI "https://github.com/${REPO}/releases/latest" | tr -d '\r' | sed -n 's|^[Ll]ocation: .*/tag/||p' | tail -n 1)
if [ -z "$VERSION" ]; then
  echo "Error: could not determine latest version from ${REPO}." >&2
  exit 1
fi
URL="https://github.com/${REPO}/releases/download/${VERSION}/${FILENAME}"

TMP=$(mktemp "${TMPDIR:-/tmp}/weclaw-download.XXXXXX")
cleanup() { rm -f "$TMP"; }
trap cleanup EXIT HUP INT TERM

echo "Downloading ${URL}..."
curl -fsSL -o "$TMP" "$URL"
EXPECTED=$(curl -fsSL "${URL}.sha256" | awk 'NR == 1 {print $1}')
if [ -z "$EXPECTED" ]; then
  echo "Error: checksum file is empty." >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL=$(sha256sum "$TMP" | awk '{print $1}')
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL=$(shasum -a 256 "$TMP" | awk '{print $1}')
else
  echo "Error: sha256sum or shasum is required." >&2
  exit 1
fi
if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "Error: SHA256 mismatch; refusing to install." >&2
  exit 1
fi
chmod 0755 "$TMP"

if [ ! -d "$INSTALL_DIR" ]; then
  if [ -w "$(dirname "$INSTALL_DIR")" ]; then
    mkdir -p "$INSTALL_DIR"
  else
    sudo mkdir -p "$INSTALL_DIR"
  fi
fi
if [ -w "$INSTALL_DIR" ]; then
  RUN=""
else
  RUN="sudo"
fi

DEST="${INSTALL_DIR}/${BINARY}"
STAGED="${INSTALL_DIR}/.${BINARY}.new.$$"
BACKUP="${INSTALL_DIR}/.${BINARY}.bak.$(date +%Y%m%d%H%M%S).$$"
$RUN cp "$TMP" "$STAGED"
$RUN chmod 0755 "$STAGED"
if [ -e "$DEST" ]; then
  $RUN mv "$DEST" "$BACKUP"
fi
if ! $RUN mv "$STAGED" "$DEST"; then
  if [ -e "$BACKUP" ]; then
    $RUN mv "$BACKUP" "$DEST"
  fi
  echo "Error: install failed; previous binary restored." >&2
  exit 1
fi
echo "Previous binary (if any) kept at ${BACKUP}"
$RUN ls -1t "${INSTALL_DIR}/.${BINARY}.bak."* 2>/dev/null | tail -n +4 | while IFS= read -r old; do
  $RUN rm -f -- "$old"
done

if [ "$OS" = "darwin" ]; then
  xattr -d com.apple.quarantine "$DEST" 2>/dev/null || true
  xattr -d com.apple.provenance "$DEST" 2>/dev/null || true
fi

echo ""
echo "weclaw ${VERSION} installed to ${DEST}"
echo ""
echo "Get started:"
echo "  weclaw start"
