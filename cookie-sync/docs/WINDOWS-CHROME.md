# Windows + Chrome setup

Goal: Chrome on Windows exports fresh YouTube cookies to YtVault's
`data/cookies.txt` on the NAS. Chrome 127+ App-Bound Encryption (`v20`) makes
direct cookie-DB reads impossible on Windows; the MV3 extension + Native
Messaging host reads cookies inside Chrome and writes the file atomically.

Placeholders used below:

- `<NAS>` — NAS hostname/IP (e.g. `192.168.5.219`).
- `<share>` — SMB share exposing the YtVault `data` directory.
- `<you>` — your Windows username.

The NAS directory must be accessible over SMB, e.g.
`\\<NAS>\<share>\...\data\cookies.txt`. The container sees the same file as
`/data/cookies.txt` (YtVault's `YTVAULT_COOKIES_PATH`). See
[NAS-YTVAULT.md](NAS-YTVAULT.md) for the NAS side and permissions.

## 1. Build / gather the files

On Windows with Go 1.26+: from the repo's `cookie-sync/` directory run the
PowerShell equivalents, or build in WSL and copy the results:

```sh
cd cookie-sync
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" \
  -o dist/cookie-sync-host.exe ./cmd/cookie-sync-host
./scripts/build-extension.sh
```

Copy to `C:\Users\<you>\ytvault-cookie-sync\`:

```
cookie-sync-host.exe                  # from dist/
extension-chromium\                   # dist/chromium: manifest.json + background.js
scripts\install-windows.ps1
testdata\cookies_valid.json
testdata\cookies_guest.json
config.json                           # created in step 2
```

## 2. Create config.json

Copy `config.example.json` and edit it. Save as UTF-8 **without BOM** (old
Notepad adds a BOM; VS Code / PowerShell `UTF8` no-BOM is fine). Use forward
slashes in JSON paths so backslashes do not need escaping:

```json
{
  "output_path": "//<NAS>/<share>/.../data/cookies.txt",
  "allowed_domains": [".youtube.com", ".google.com"],
  "required_auth_cookies": ["SID", "HSID", "SSID", "LOGIN_INFO", "__Secure-1PSID", "__Secure-3PSID"],
  "webhook_url": "",
  "webhook_on_failure_only": true,
  "smb_compat_mode": true
}
```

Notes:

- A mapped drive (`"Z:/ytvault/data/cookies.txt"`) works if Chrome's process
  can see the mapping; the UNC form (`//<NAS>/...`) is more robust.
- `smb_compat_mode: true` is recommended for SMB/CIFS targets: it tolerates
  chmod/fsync differences.
- `webhook_url` is optional and must resolve to a public address (YtVault's
  `netguard` policy blocks loopback/LAN/private targets).
- The host never takes an output path from the extension; only this file
  controls the destination.
- Restrict the config to your account (PowerShell):

  ```powershell
  $p = "$env:USERPROFILE\ytvault-cookie-sync"
  icacls "$p" /inheritance:r /grant:r "$env:USERNAME:(OI)(CI)F"
  ```

## 3. Register the Native Messaging host

```powershell
cd "$env:USERPROFILE\ytvault-cookie-sync"
powershell -ExecutionPolicy Bypass -File .\install-windows.ps1 `
  -Browser chrome -Binary .\cookie-sync-host.exe
```

Verify:

```powershell
Get-Content "$env:APPDATA\cookie-sync\com.cookiesync.host.json"
Get-ItemProperty "HKCU:\Software\Google\Chrome\NativeMessagingHosts\com.cookiesync.host"
```

The manifest must contain:

- `"path"`: absolute path ending in `cookie-sync-host.exe`;
- `"allowed_origins"`: `["chrome-extension://lakdnbdgmfmifeaeppclpjioocmocila/"]`.

## 4. Load the extension

1. Open `chrome://extensions`.
2. Enable **Developer mode**.
3. **Load unpacked** → select
   `C:\Users\<you>\ytvault-cookie-sync\extension-chromium`.
4. Confirm the extension ID is `lakdnbdgmfmifeaeppclpjioocmocila` (pinned by
   the `key` in `manifest.chromium.json`; do not edit it).

Open the service worker console: `chrome://extensions` → **YtVault Cookie
Sync** → **Inspect views: service worker** (or click the "service worker"
link).

## 5. Test the host from PowerShell

```powershell
cd "$env:USERPROFILE\ytvault-cookie-sync"

# Valid fixture, full pipeline without touching the destination:
.\cookie-sync-host.exe --config .\config.json `
  --input-fixture .\testdata\cookies_valid.json --dry-run

# Write the valid fixture to a scratch file first:
.\cookie-sync-host.exe --config .\config.json `
  --input-fixture .\testdata\cookies_valid.json `
  --output-tmp "$env:TEMP\cookies.test.txt"

# Guest fixture must fail with exit code 1 and no_auth_cookies:
.\cookie-sync-host.exe --config .\config.json `
  --input-fixture .\testdata\cookies_guest.json --dry-run
echo "guest exit=$LASTEXITCODE"
```

Expected valid dry-run: JSON `ok: true`, `status: "dry_run"`, `cookie_count: 4`,
non-empty `auth_cookies_matched`. Guest: `ok: false`,
`error_code: "no_auth_cookies"`, exit 1. Output/response/logs never contain
cookie values.

## 6. First real sync from Chrome

1. Make sure Chrome (this profile) is logged in to <https://www.youtube.com>.
2. In the service-worker console run:

   ```js
   cookieSyncNow()
   ```

   Then inspect the result:

   ```js
   await chrome.storage.local.get("lastResult")
   ```

   Success looks like `{ok: true, status: "written", cookie_count: N}`, and the
   console logs `[cookie-sync] sync: written cookies= N`.
3. Check the destination from Windows or the NAS:

   ```powershell
   Get-Item "\\<NAS>\<share>\...\data\cookies.txt" | Select-Object Length,LastWriteTime
   Get-FileHash "\\<NAS>\<share>\...\data\cookies.txt" -Algorithm SHA256
   Get-Content "\\<NAS>\<share>\...\data\cookies.txt" -TotalCount 5
   ```

   The first line is `# Netscape HTTP Cookie File`; login cookies use the
   `#HttpOnly_` prefix. Do not paste the file into chats/logs.
4. Verify on the NAS side that YtVault sees it and accepts the login:
   - `curl -fsS http://<NAS>:8080/api/v1/cookies/status` → `exists: true`,
     `hasLoginCookies: true`;
   - `curl -fsS -X POST http://<NAS>:8080/api/v1/cookies/validate` →
     `valid: true` (or `stale` / `failed` as documented in
     [NAS-YTVAULT.md](NAS-YTVAULT.md)).
5. Check the file contains the login cookie names, e.g.
   `Select-String -Path ... -Pattern '\t(SID|LOGIN_INFO|__Secure-1PSID)\t'`.
   On a local disk the mode is 0600; SMB may not map POSIX modes — protect it
   with the NAS share ACL anyway.

The extension also runs on a 30-minute alarm and on relevant
`cookies.onChanged` events (at most one write per 60 seconds, with a trailing
retry). Re-logging in shortly after a failed sync therefore lands at the end
of the 60-second window rather than waiting for the next alarm.

## 7. Guest-state (no overwrite) test

The allowlist includes `.google.com`, so merely signing out of YouTube while
still signed in to Google can leave `SID` cookies behind. Use a clean Chrome
profile not signed in to Google/YouTube (load the same extension there), or
clear all cookies for both `youtube.com` and `google.com`:

```powershell
$f = "\\<NAS>\<share>\...\data\cookies.txt"
$before = Get-FileHash $f -Algorithm SHA256
$beforeTime = (Get-Item $f).LastWriteTimeUtc
```

Trigger `cookieSyncNow()` in the signed-out profile/context. Expect:

- `lastResult.ok: false`, `error_code: "no_auth_cookies"`;
- `$before` hash and `$beforeTime` unchanged;
- no `.cookies.txt.tmp-*` or `cookies.txt.lock` leftovers next to the file.

Then sign back in and trigger `cookieSyncNow()` again.

## 8. SMB / network mount check

With `output_path` pointing at the real SMB directory and
`smb_compat_mode: true`:

```js
cookieSyncNow(); // wait for the result, then run it once more
```

Both writes must succeed, with no permission errors, no leftover temp files
or `.lock` files, and a fresh `LastWriteTime`. The lock waits up to 10 seconds;
stale lock files older than 5 minutes are reclaimed automatically. Rename is
retried up to 5 times (150 ms apart). If the NAS share lacks rename-over-
existing support, rename fails safely and the old file stays intact.

## 9. Sanitized logging check

Confirm none of these contain cookie values:

- service-worker console output and `storage.local` `lastResult`
  (expected fields: `ok`, `status`, `cookie_count`, `error_code`, `at`);
- webhook receiver payload (if configured: only `status`, `cookie_count`,
  `auth_cookies_matched` names, `error_code`);
- any terminal output from `cookie-sync-host.exe` (stderr summary has source,
  counts, auth cookie names, status only).

## Troubleshooting

- **`Specified native messaging host not found`** — re-run the install
  script, check the manifest `path` is absolute and the exe exists, restart
  Chrome.
- **`Access to the specified native messaging host is forbidden`** — the
  extension ID is not `lakdnbdgmfmifeaeppclpjioocmocila` or the manifest's
  `allowed_origins` was edited.
- **`config_error`** — `config.json` is missing/not next to the exe, is not
  valid UTF-8 without BOM, or has an invalid field. Validate manually with the
  step 5 command.
- **`no_auth_cookies`** — this Chrome profile is not logged in (or all login
  cookies expired); sign in at youtube.com. The old `cookies.txt` is kept.
- **`write_failed`** — check the SMB path is writable/renamable from this
  Windows user; try `smb_compat_mode: true`; check antivirus isn't holding the
  file (rename is retried 5 times). If a stale `.lock` remains, remove it once
  no host is running, or wait 5 minutes.
- **`config permissions are too open`** — restrict the config ACL as above.
- **Extension alarm seems idle** — the browser must be running; use
  `cookieSyncNow()` for an immediate check.
