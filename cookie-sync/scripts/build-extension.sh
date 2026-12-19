#!/usr/bin/env bash
# Build loadable extension folders under cookie-sync/dist/ so the source tree
# keeps manifest.chromium.json and manifest.firefox.json without a generated
# manifest.json tracked in Git.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
DIST="$ROOT/dist"

rm -rf "$DIST/chromium" "$DIST/firefox"
for browser in chromium firefox; do
  mkdir -p "$DIST/$browser"
  cp "$ROOT/extension/background.js" "$DIST/$browser/background.js"
  cp "$ROOT/extension/manifest.$browser.json" "$DIST/$browser/manifest.json"
done

echo "Built extension bundles:"
echo "  Chromium (Chrome/Edge/Brave): $DIST/chromium"
echo "  Firefox:                     $DIST/firefox"
