# cookie-sync (v1)

Exports fresh YouTube login cookies from a desktop browser and atomically
writes a Netscape `cookies.txt` that YtVault reads (see issue #99 and the
cookie-file watcher from #98).

Chrome / Edge / Brave / Firefox use the Native Messaging path:

```
MV3 extension (alarms + cookies.onChanged, debounced)
  -> chrome/browser.runtime.sendNativeMessage("com.cookiesync.host", ...)
  -> cookie-sync-host (short-lived Go stdio process)
       filter -> login-cookie validation -> Netscape format
       -> same-dir temp file (0600) -> fsync -> rename
```

macOS Safari has no MV3 bridge; the host also has a local provider that reads
`Cookies.binarycookies` in one CLI run:

```
cookie-sync-host --config config.json --safari-cookies <Cookies.binarycookies>
  -> same filter/validate/format/atomic-write pipeline
```

No background daemon, localhost HTTP port or OS scheduler is needed for the
browser extension path: the browser starts the host on demand and the host
exits after one export. Safari can be run manually or from a LaunchAgent.
If the export is not a logged-in session, the host fails and leaves the
existing output file untouched.

See also the step-by-step setup guides:
- [Windows + Chrome](docs/WINDOWS-CHROME.md)
- [macOS + Safari](docs/MACOS-SAFARI.md)
- [NAS / YtVault side](docs/NAS-YTVAULT.md)

## Files

- `cmd/cookie-sync-host/` — CLI/native host entry point.
- `internal/` — config, protocol framing, providers (bridge + fixture file +
  Safari binarycookies), validator, Netscape formatter, atomic sink,
  sanitized webhook.
- `extension/` — shared `background.js` plus Chromium and Firefox manifests.
- `scripts/` — extension bundle build script and per-OS Native Messaging host
  registration scripts.
- `testdata/` — synthetic fixtures only (no real credentials).

This is a separate Go module (`cookie-sync/go.mod`, stdlib only; it reuses
`../internal/netguard` for the optional webhook via a local `replace`), so
the root module's `go test ./...` and Docker build do not include it.

## Build

```sh
cd cookie-sync
go build -trimpath -ldflags "-s -w" -o bin/cookie-sync-host ./cmd/cookie-sync-host
```

Windows: add `.exe`. Cross-compile with `CGO_ENABLED=0 GOOS=windows GOARCH=amd64`.
The same three targets are built by CI.

## Configuration

Copy the template next to the binary (the host resolves `config.json` in this
order: `--config` flag, `COOKIE_SYNC_CONFIG` env var, directory of the
executable; it does not trust the browser-chosen working directory) and
restrict it:

```sh
cp config.example.json bin/config.json
chmod 600 bin/config.json
```

```json
{
  "output_path": "/mnt/share/cookies/youtube.txt",
  "allowed_domains": [".youtube.com", ".google.com"],
  "required_auth_cookies": ["SID", "HSID", "SSID", "LOGIN_INFO", "__Secure-1PSID", "__Secure-3PSID"],
  "webhook_url": "",
  "webhook_on_failure_only": true,
  "smb_compat_mode": false
}
```

- `output_path` — the only destination the host will ever write. The extension
  message cannot carry a path. A relative path is resolved against the config
  file's directory, not the host's working directory.
- `allowed_domains` — domain suffix allowlist; keep it to YouTube/Google.
- `required_auth_cookies` — at least one must be present, non-empty and
  unexpired before any write happens (aligned with `internal/ytdlp/ytdlp.go`).
- `webhook_url` — optional HTTP(S) endpoint. Must resolve to public addresses
  (same `netguard` policy as YtVault: no loopback/LAN/private targets, no
  proxy, redirect hops are re-validated). Payload contains only `status`,
  `cookie_count`, `auth_cookies_matched` (names) and `error_code`; endpoint
  URLs are never logged.
- `webhook_on_failure_only` — when true, only failures trigger the webhook.
- `smb_compat_mode` — tolerates chmod/fsync failures on SMB/CIFS mounts.
  Rename is retried up to 5 times (150 ms apart) on every filesystem; temp
  cleanup and atomic replace still apply.

Non-Windows hosts warn when `config.json` is readable by group/others; they
still proceed. `required_auth_cookies` and `allowed_domains` must be non-empty
and unknown JSON keys are rejected.

## Extension installation

`extension/` holds `manifest.chromium.json`, `manifest.firefox.json` and the
shared `background.js`. Browsers require the file to be named `manifest.json`,
so build loadable bundles outside the source tree (with the repo's `dist/`
ignored) instead of renaming files inside `extension/`:

```sh
cd cookie-sync
./scripts/build-extension.sh
# dist/chromium/manifest.json + background.js  (Chrome / Edge / Brave)
# dist/firefox/manifest.json  + background.js  (Firefox)
```

Copy `dist/chromium` or `dist/firefox` to a persistent location outside the
repo if you want it independent of checkout cleanups; Chrome reloads unpacked
extensions from the path you load at startup.

### Chrome / Edge / Brave (unpacked)

1. Open `chrome://extensions` (or `edge://extensions`, `brave://extensions`).
2. Enable **Developer mode** → **Load unpacked** → choose `dist/chromium`
   (or your copied persistent folder).
3. Confirm the extension ID is `lakdnbdgmfmifeaeppclpjioocmocila` (pinned by the
   `key` field in `manifest.chromium.json`; do not remove it, or the native
   host allowlist will no longer match).

### Firefox

1. Open `about:debugging#/runtime/this-firefox` → **Load Temporary Add-on** →
   select `dist/firefox/manifest.json` (or the copied persistent folder).
2. Temporary add-ons disappear when Firefox restarts. For permanent use, sign
   the extension through addons.mozilla.org (unlisted) or use a policy /
   Developer Edition with unsigned add-ons enabled; Gecko ID is
   `cookiesync@ytvault.local`.

Permissions are limited to `cookies`, `alarms`, `nativeMessaging`, `storage`
and host permissions `*://*.youtube.com/*`, `*://*.google.com/*`.

### Triggers and intervals

- A periodic `alarms` alarm (default 30 minutes) is recreated on install and
  browser startup.
- `cookies.onChanged` for YouTube/Google domains schedules an event-driven sync.
- At most one write per 60 seconds: bursts are coalesced via a trailing
  one-shot alarm scheduled at `lastSyncAt + 60s`, and `lastSyncAt` is persisted
  in `storage.local` so service-worker restarts do not reset the throttle.
  A cookie change that arrives while an export is already running also queues
  a trailing retry after that export finishes, so re-logging in shortly after
  a failed/successful sync lands at the end of the 60-second window instead
  of waiting for the next periodic alarm.
- Change the period (minutes, 1–1440) from the extension's service-worker
  console:

  ```js
  chrome.storage.local.set({ syncIntervalMinutes: 15 })
  ```

  (Firefox: `browser.storage.local.set({ syncIntervalMinutes: 15 })`.)
- The browser must be running for exports to happen; there is no daemon.

## Native Messaging host registration

All scripts register the host name `com.cookiesync.host` and require an
absolute path to the host binary. Put `config.json` next to that binary (GUI
browsers often do not inherit shell environment variables).

```sh
# Linux
./scripts/install-linux.sh --browser chrome --binary ./bin/cookie-sync-host
./scripts/install-linux.sh --browser edge   --binary ./bin/cookie-sync-host
./scripts/install-linux.sh --browser brave  --binary ./bin/cookie-sync-host
./scripts/install-linux.sh --browser firefox --binary ./bin/cookie-sync-host

# macOS
./scripts/install-macos.sh  --browser chrome --binary ./bin/cookie-sync-host
```

```powershell
# Windows (per-browser registry key)
.\scripts\install-windows.ps1 -Browser chrome -Binary .\bin\cookie-sync-host.exe
.\scripts\install-windows.ps1 -Browser edge   -Binary .\bin\cookie-sync-host.exe
.\scripts\install-windows.ps1 -Browser brave  -Binary .\bin\cookie-sync-host.exe
.\scripts\install-windows.ps1 -Browser firefox -Binary .\bin\cookie-sync-host.exe
```

Manifest locations written by the scripts:

| Browser | Linux | macOS | Windows registry (HKCU) |
| --- | --- | --- | --- |
| Chrome | `~/.config/google-chrome/NativeMessagingHosts/` | `~/Library/Application Support/Google/Chrome/NativeMessagingHosts/` | `Software\Google\Chrome\NativeMessagingHosts\com.cookiesync.host` |
| Chromium | `~/.config/chromium/NativeMessagingHosts/` | `~/Library/Application Support/Chromium/NativeMessagingHosts/` | `Software\Chromium\NativeMessagingHosts\com.cookiesync.host` |
| Edge | `~/.config/microsoft-edge/NativeMessagingHosts/` | `~/Library/Application Support/Microsoft Edge/NativeMessagingHosts/` | `Software\Microsoft\Edge\NativeMessagingHosts\com.cookiesync.host` |
| Brave | `~/.config/BraveSoftware/Brave-Browser/NativeMessagingHosts/` | `~/Library/Application Support/BraveSoftware/Brave-Browser/NativeMessagingHosts/` | `Software\BraveSoftware\Brave-Browser\NativeMessagingHosts\com.cookiesync.host` |
| Firefox | `~/.mozilla/native-messaging-hosts/` | `~/Library/Application Support/Mozilla/NativeMessagingHosts/` | `Software\Mozilla\NativeMessagingHosts\com.cookiesync.host` |

Chromium-family manifests use `allowed_origins` with the pinned extension ID;
Firefox uses `allowed_extensions` with the Gecko ID.

## Verify before relying on it

```sh
cd cookie-sync
# Full pipeline without writing:
./bin/cookie-sync-host --config bin/config.json \
  --input-fixture testdata/cookies_valid.json --dry-run
# -> {"ok":true,"status":"dry_run","cookie_count":4,...}, exit 0

# Guest fixture must fail and exit non-zero:
./bin/cookie-sync-host --config bin/config.json \
  --input-fixture testdata/cookies_guest.json --dry-run
# -> {"ok":false,"error_code":"no_auth_cookies",...}, exit 1

# Write a synthetic file to a scratch path:
./bin/cookie-sync-host --config bin/config.json \
  --input-fixture testdata/cookies_valid.json --output-tmp /tmp/cookies.test.txt
```

A real Safari test can be run without writing:

```sh
./cookie-sync-host --config bin/config.json \
  --safari-cookies "$HOME/Library/Containers/com.apple.Safari/Data/Library/Cookies/Cookies.binarycookies" \
  --dry-run
```

The extension's last outcome (`ok`, `status`, `cookie_count`, `error_code`,
timestamp — never values) is stored in `storage.local` under `lastResult` and
logged in the service-worker console. Run `cookieSyncNow()` in the
service-worker console to trigger an export immediately. In Native Messaging mode a failed export
still sends `{ok:false, error_code,...}` and exits 0 so the browser delivers
that structured error instead of replacing it with "Native host has exited";
CLI/`--input-fixture` runs exit non-zero on failure. Host diagnostics go to
stderr with only sanitized source/profile tag, counts, cookie names and status.

## Multi-profile / multi-browser rule

**One `output_path` must correspond to one active logged-in browser profile.**
Two logged-in accounts writing the same path will overwrite each other (guest
exports are already rejected, so a guest profile cannot replace a valid file).
To sync different browsers to different outputs, register each browser with
its own copy of the host binary/config directory; profiles inside the same
browser installation share one extension and cannot be separated.

The host serializes writes with a same-directory `<output>.lock` file
containing a random ownership token, and uses a same-directory temp file
followed by rename, so readers never see a partial file. A writer waits up to
10 seconds for the lock and re-verifies ownership before rename; unlock only
removes the lock if the token still matches. Lock files older than 5 minutes
are treated as stale and removed automatically, so a crashed client or
dropped SMB connection can delay writes by up to 5 minutes but cannot wedge
them permanently. On SMB/CIFS mounts `chmod 0600` may silently not apply and
rename semantics vary; enable `smb_compat_mode` if needed (tolerance for
chmod/fsync failures), verify with a scratch path on the mount, and rely on
directory permissions for protection. The output directory must be writable
only by the sync user (and the YtVault container): a shared writable directory
can replace files regardless of temp naming.

## Upgrade

1. Rebuild/replace `cookie-sync-host` at the same path (no re-registration
   needed if the path is unchanged).
2. If the extension files changed, reload it from the extensions page
   (Firefox: re-load the temporary add-on or new signed build).
3. Keep `config.json` and the pinned extension key so the ID/allowed lists stay
   aligned.

## Troubleshooting

- **"Specified native messaging host not found"** — run the install script
  for the browser/profile you actually use, check the manifest's `path` is
  absolute and executable, and restart the browser. Snap/Flatpak browser
  builds may be confined away from host paths or manifests; prefer distro
  packages.
- **"Access to the specified native messaging host is forbidden"** — extension
  ID or Gecko ID does not match the manifest allowlist. Confirm the Chrome ID
  is `lakdnbdgmfmifeaeppclpjioocmocila`, fix the manifest, restart the browser.
- **Sync fails with `config_error` / "Native host has exited"** — the host
  cannot find/parse `config.json`; place it next to the binary or set
  `COOKIE_SYNC_CONFIG`, and run the host manually with `--input-fixture`.
- **`no_auth_cookies`** — the browser profile is not logged in to YouTube, or
  the login cookies are expired (session cookies with expiry 0 are accepted).
  Log in and confirm at <https://www.youtube.com>. The old output stays intact.
- **`no_cookies`** — no cookies matched the allowlist after filtering.
- **Config permission warning** — `chmod 600 config.json`.
- **Nothing happens when the browser is closed** — expected; there is no
  daemon. Exports resume on next start / alarm / cookie change.
- **Firefox add-on disappears after restart** — temporary add-ons are not
  persistent; sign or install a permanent build.
- **No write on SMB** — check directory permissions and rename support, try
  `smb_compat_mode: true`, and test with `--output-tmp` on the same mount.
  A leftover `<output>.lock` from an interrupted client is removed after the
  5-minute stale TTL (or delete it manually once no host is running).

## Tests

```sh
cd cookie-sync
gofmt -l .
go vet ./...
go test -race -count=1 ./...
```

Golden (`testdata/expected.cookies.txt`), guest-state overwrite protection,
dry-run no-write, Native Messaging framing, sink locking and the Safari
`Cookies.binarycookies` parser are covered. Fixtures contain synthetic values
only; `testdata/synthetic.binarycookies` is a synthetic binary-cookie file.

## Deferred to v2

macOS/Linux Chromium local DB read, JSON/HAR formatters, multi-job config,
and bundled OS-native scheduler registration for non-extension providers
(Safari can already be scheduled with a LaunchAgent; see
`docs/MACOS-SAFARI.md`).
