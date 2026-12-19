#!/usr/bin/env bash
# Register cookie-sync-host as a Native Messaging host for one browser.
# Usage: ./install-macos.sh --browser chrome [--binary /path/to/cookie-sync-host]
set -euo pipefail

HOST_NAME="com.cookiesync.host"
# Derived from extension/manifest.chromium.json "key".
EXTENSION_ID="lakdnbdgmfmifeaeppclpjioocmocila"
FIREFOX_EXTENSION_ID="cookiesync@ytvault.local"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BINARY="$SCRIPT_DIR/../bin/cookie-sync-host"
BROWSER="chrome"

usage() {
  echo "Usage: $0 --browser chrome|chromium|edge|brave|firefox [--binary PATH]"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --browser)
      [[ $# -ge 2 ]] || { usage >&2; exit 2; }
      BROWSER="$2"
      shift 2
      ;;
    --binary)
      [[ $# -ge 2 ]] || { usage >&2; exit 2; }
      BINARY="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

case "$BROWSER" in
  chrome)   TARGET_DIR="$HOME/Library/Application Support/Google/Chrome/NativeMessagingHosts" ;;
  chromium) TARGET_DIR="$HOME/Library/Application Support/Chromium/NativeMessagingHosts" ;;
  edge)     TARGET_DIR="$HOME/Library/Application Support/Microsoft Edge/NativeMessagingHosts" ;;
  brave)    TARGET_DIR="$HOME/Library/Application Support/BraveSoftware/Brave-Browser/NativeMessagingHosts" ;;
  firefox)  TARGET_DIR="$HOME/Library/Application Support/Mozilla/NativeMessagingHosts" ;;
  *)
    echo "Unsupported browser: $BROWSER" >&2
    usage >&2
    exit 2
    ;;
esac

if [[ ! -x "$BINARY" ]]; then
  echo "Host binary not found or not executable: $BINARY" >&2
  exit 1
fi
BINARY_ABS="$(cd "$(dirname "$BINARY")" && pwd)/$(basename "$BINARY")"
if [[ "$BINARY_ABS" =~ [[:cntrl:]] ]]; then
  echo "Host binary path contains control characters" >&2
  exit 1
fi

json_escape() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  printf '%s' "$s"
}

mkdir -p "$TARGET_DIR"
MANIFEST="$TARGET_DIR/$HOST_NAME.json"
TMP_MANIFEST="$(mktemp "$TARGET_DIR/.$HOST_NAME.XXXXXX")"
trap 'rm -f "$TMP_MANIFEST"' EXIT

if [[ "$BROWSER" == "firefox" ]]; then
  cat >"$TMP_MANIFEST" <<EOF
{
  "name": "$HOST_NAME",
  "description": "YtVault cookie-sync native host",
  "path": "$(json_escape "$BINARY_ABS")",
  "type": "stdio",
  "allowed_extensions": ["$FIREFOX_EXTENSION_ID"]
}
EOF
else
  cat >"$TMP_MANIFEST" <<EOF
{
  "name": "$HOST_NAME",
  "description": "YtVault cookie-sync native host",
  "path": "$(json_escape "$BINARY_ABS")",
  "type": "stdio",
  "allowed_origins": ["chrome-extension://$EXTENSION_ID/"]
}
EOF
fi
chmod 0644 "$TMP_MANIFEST"
mv -f "$TMP_MANIFEST" "$MANIFEST"
trap - EXIT

echo "Installed $HOST_NAME for $BROWSER"
echo "Manifest: $MANIFEST"
echo "Binary:   $BINARY_ABS"
echo "Reminder: place config.json next to the binary (or set COOKIE_SYNC_CONFIG), chmod 0600."
