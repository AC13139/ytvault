# macOS + Safari setup

Goal: export fresh YouTube login cookies from Safari on macOS to YtVault's
`data/cookies.txt` without manual export. Safari has no Chrome/Firefox-style
Native Messaging bridge here, so the host reads Safari's
`Cookies.binarycookies` store directly in one CLI run (pure Go parser) and
writes the result atomically. Run it manually or schedule it with a LaunchAgent.

Placeholders:

- `<NAS>` — NAS hostname/IP (e.g. `192.168.5.219`).
- `<share>` — SMB share exposing the YtVault `data` directory.
- `<you>` — your macOS username.

The NAS directory must be mounted on macOS, e.g.
`/Volumes/<share>/.../data/cookies.txt`. The container sees the same file as
`/data/cookies.txt`. See [NAS-YTVAULT.md](NAS-YTVAULT.md) for the NAS side and
permissions.

## 1. Build the host

On the Mac with Go 1.26+ (Apple Silicon: `GOARCH=arm64`; Intel: `amd64`):

```sh
cd cookie-sync
mkdir -p bin
go build -trimpath -ldflags "-s -w" -o bin/cookie-sync-host ./cmd/cookie-sync-host
```

Or cross-compile on Linux/WSL with `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64`
(use `amd64` for an Intel Mac) and copy `bin/cookie-sync-host` over (mark it
executable).

## 2. Create the config and folder

```sh
mkdir -p ~/ytvault-cookie-sync
cp cookie-sync-host ~/ytvault-cookie-sync/cookie-sync-host
cp cookie-sync/config.example.json ~/ytvault-cookie-sync/config.json
chmod 700 ~/ytvault-cookie-sync
chmod 600 ~/ytvault-cookie-sync/config.json
```

Edit `~/ytvault-cookie-sync/config.json`:

```json
{
  "output_path": "/Volumes/<share>/.../data/cookies.txt",
  "allowed_domains": [".youtube.com", ".google.com"],
  "required_auth_cookies": ["SID", "HSID", "SSID", "LOGIN_INFO", "__Secure-1PSID", "__Secure-3PSID"],
  "webhook_url": "",
  "webhook_on_failure_only": true,
  "smb_compat_mode": true
}
```

Notes:

- `output_path` must be the mounted NAS path that maps to the YtVault
  container's `/data/cookies.txt` (not a path inside the container).
- `smb_compat_mode: true` is recommended over SMB/CIFS; macOS SMB mounts may
  not honor 0600. Protect the file with the NAS share ACL.
- A relative `output_path` is resolved against the config file's directory.
- `webhook_url` is optional and must resolve to a public address (YtVault's
  `netguard` policy blocks loopback/LAN/private targets).

## 3. Locate Safari's cookie file and grant Full Disk Access

Modern Safari (sandboxed):

```sh
SAFARI_COOKIES="$HOME/Library/Containers/com.apple.Safari/Data/Library/Cookies/Cookies.binarycookies"
```

Older macOS may use:

```sh
SAFARI_COOKIES="$HOME/Library/Cookies/Cookies.binarycookies"
```

Check which exists and that the file is readable:

```sh
ls -l "$SAFARI_COOKIES"
xxd -l 4 "$SAFARI_COOKIES"     # must print: 636f 6f6b  ("cook")
```

Reading this file requires **Full Disk Access**:

1. Open **System Settings → Privacy & Security → Full Disk Access**.
2. Add **Terminal** (or iTerm) for manual runs, and add
   `~/ytvault-cookie-sync/cookie-sync-host` for the LaunchAgent below.
3. Quit and reopen Terminal.

Make sure Safari is logged in to <https://www.youtube.com>.

## 4. Dry-run and real run

```sh
cd ~/ytvault-cookie-sync
./cookie-sync-host --config ./config.json \
  --safari-cookies "$SAFARI_COOKIES" --dry-run
```

Success: JSON `ok: true`, `status: "dry_run"`, `cookie_count > 0`, and
`auth_cookies_matched` includes one of the login names (e.g. `SID`,
`__Secure-1PSID`). Failure codes:

- `safari_error` — file missing/unreadable (`operation not permitted` means
  Full Disk Access is missing), or the binarycookies file was mid-write/corrupt.
- `no_auth_cookies` — Safari is not logged in to YouTube (or all login
  cookies expired). The old `cookies.txt` is not touched.
- `no_cookies` — no cookies matched `allowed_domains`.

Write for real:

```sh
./cookie-sync-host --config ./config.json \
  --safari-cookies "$SAFARI_COOKIES"
```

Then check the destination without printing secrets:

```sh
ls -l /Volumes/<share>/.../data/cookies.txt
head -n 1 /Volumes/<share>/.../data/cookies.txt   # # Netscape HTTP Cookie File
grep -c '^#HttpOnly_' /Volumes/<share>/.../data/cookies.txt
shasum -a 256 /Volumes/<share>/.../data/cookies.txt
```

On local disk the host writes mode 0600. SMB may not preserve POSIX mode; rely
on the share ACL.

Verify login state:

- On the NAS side, `GET /api/v1/cookies/status` must show `exists: true` and
  `hasLoginCookies: true`; `POST /api/v1/cookies/validate` should show
  `valid: true` (or `stale` / `failed` — see
  [NAS-YTVAULT.md](NAS-YTVAULT.md)).
- Or on a machine with yt-dlp:

  ```sh
  yt-dlp --cookies /Volumes/<share>/.../data/cookies.txt \
    --skip-download "https://www.youtube.com/watch?v=<test-video>"
  ```

  It should parse the file without errors and recognize the logged-in session.

## 5. Schedule with a LaunchAgent (optional)

Create `~/Library/LaunchAgents/com.ytvault.cookie-sync.plist`
(`StartInterval` is seconds; 1800 = 30 minutes):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.ytvault.cookie-sync</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/<you>/ytvault-cookie-sync/cookie-sync-host</string>
    <string>--config</string>
    <string>/Users/<you>/ytvault-cookie-sync/config.json</string>
    <string>--safari-cookies</string>
    <string>/Users/<you>/Library/Containers/com.apple.Safari/Data/Library/Cookies/Cookies.binarycookies</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>StartInterval</key><integer>1800</integer>
  <key>StandardErrorPath</key><string>/Users/<you>/ytvault-cookie-sync/cookie-sync.err.log</string>
  <key>StandardOutPath</key><string>/Users/<you>/ytvault-cookie-sync/cookie-sync.out.log</string>
</dict>
</plist>
```

Load and test:

```sh
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.ytvault.cookie-sync.plist
launchctl kickstart -k gui/$(id -u)/com.ytvault.cookie-sync
tail -n 5 ~/ytvault-cookie-sync/cookie-sync.err.log
```

Logs contain only source/counts/auth cookie names/status and the JSON status
summary — no cookie values. The LaunchAgent needs Full Disk Access for
`cookie-sync-host` (add the binary in System Settings as noted in step 3).
Safari must be used/logged in for cookies to rotate and stay fresh; each run
reads the current binarycookies file. If Safari is mid-write, the parse fails
cleanly and the previous `cookies.txt` stays valid until the next run.

To stop scheduling:

```sh
launchctl bootout gui/$(id -u) ~/Library/LaunchAgents/com.ytvault.cookie-sync.plist
```

## 6. Guest-state (no overwrite) test

Safari sign-out caveat: `allowed_domains` includes `.google.com`, so signing
out of YouTube while still signed in to Google can leave login-named cookies
behind. For a clean guest test, remove website data for both `youtube.com` and
`google.com` in **Safari → Settings → Privacy → Manage Website Data**, or use
a Safari profile that is not signed in to Google/YouTube.

```sh
F=/Volumes/<share>/.../data/cookies.txt
shasum -a 256 "$F" > /tmp/cookie.before
stat -f '%m %z' "$F" >> /tmp/cookie.before
./cookie-sync-host --config ./config.json --safari-cookies "$SAFARI_COOKIES"; echo "exit=$?"
```

Expect exit code 1, JSON `ok: false, error_code: "no_auth_cookies"`, the sha256
and mtime unchanged, and no `.cookies.txt.tmp-*` or `cookies.txt.lock`
leftovers in the directory. Log back in and run again to refresh.

## 7. SMB / secrets checklist

- Run the real command twice in a row; both writes must succeed with no
  leftover `.lock`/`.tmp-*` files (the lock waits up to 10 s; stale locks are
  reclaimed after 5 minutes; rename is retried 5 times, 150 ms apart).
- Check `~/ytvault-cookie-sync/cookie-sync.err.log` and
  `cookie-sync.out.log`: no cookie values. Check the NAS `/api/v1/cookies/status`
  response and any configured webhook: no cookie values.
- Do not paste `cookies.txt` or log files containing filesystem details into
  issues/chats.

## Troubleshooting

- **`operation not permitted`** — Full Disk Access is missing for Terminal/binary;
  re-add it and restart Terminal (or re-run the LaunchAgent).
- **`safari_error` on parse** — confirm the path exists and starts with the
  `cook` magic; if Safari is being written simultaneously, retry once.
- **`no_auth_cookies`** — sign in to YouTube in Safari; confirm the login
  cookie names appear in `--dry-run` output. Old `cookies.txt` is preserved.
- **LaunchAgent doesn't run** — check `launchctl print gui/$(id -u)/com.ytvault.cookie-sync`,
  use absolute paths in the plist, and grant Full Disk Access to the binary.
- **`config permissions are too open`** — `chmod 600 config.json`.
