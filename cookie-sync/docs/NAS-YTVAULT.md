# NAS / YtVault side setup and verification

The cookie-sync host runs on the client machine (Windows Chrome or macOS
Safari); the NAS hosts YtVault. They meet at one file: the YtVault data
directory's `cookies.txt`, which is mounted into the container as
`/data/cookies.txt` (`YTVAULT_COOKIES_PATH`, default `/data/cookies.txt`).

## 1. Find the host path behind /data

From the directory with `docker-compose.yml` / `docker-compose.prod.yml`
(normally bind-mounted `./data:/data`):

```sh
docker compose ps
docker inspect "$(docker compose ps -q api)" \
  --format '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}'
# or simply: readlink -f ./data
```

Call that host directory `<data-dir>`; the file is `<data-dir>/cookies.txt`.
Expose `<data-dir>` as an SMB share (`<share>`) that the client machine can
write, and point the client's `output_path` at it:

- Windows: `//<NAS>/<share>/.../data/cookies.txt` (or a mapped drive)
- macOS: `/Volumes/<share>/.../data/cookies.txt`

Do **not** point the client at `/data/cookies.txt` — that path only exists
inside the container.

## 2. Permissions (client write + container read)

The host needs, inside the shared directory:

- create a temp file and a `<output>.lock` file;
- rename the temp file over `cookies.txt` (replace existing);
- delete its own temp/lock files on failure.

The YtVault container runs as its non-root `ytvault` user and must be able to
read the resulting `cookies.txt`. On SMB/CIFS, POSIX modes may not map:
`cookie-sync` writes mode 0600 locally, so after the first sync check from the
NAS:

```sh
ls -ln <data-dir>/cookies.txt
docker compose exec api id
docker compose exec api ls -ln /data/cookies.txt
docker compose exec api head -c 4 /data/cookies.txt   # should be "# Ne"
```

If the container cannot read the file, YtVault will report the cookie file as
missing/unreadable. Fix the SMB share ACL / NAS group ownership (or the
container's user/group mapping) so the container user can read the file,
without making the share world-readable. Keep the file protected: it is a
credential.

## 3. YtVault configuration expectations

`docker-compose*.yml` already sets:

```yaml
volumes:
  - ./data:/data
environment:
  YTVAULT_COOKIES_PATH: /data/cookies.txt
```

No YtVault restart is required for updates: the worker watches the **content**
of `cookies.txt` (see #98), including replacement by an external writer via
rename. When the content changes, tasks waiting for new cookies are released
automatically, and `/api/v1/cookies/status` reports `cookieFileChangedAt`.

> **Version note:** automatic detection/release of externally replaced cookies
> is from #98. Check that the running image includes it (e.g.
> `GET /api/v1/version`, and `cookieFileChangedAt` in the status response). On
> an older image, upload/validate manually or use **I confirmed the cookies are
> new** (`POST /api/v1/cookies/assume-valid`) after a sync until updated.

## 4. Verify from the NAS after a client sync

If HTTP Basic auth is enabled (`YTVAULT_AUTH_USER`/`YTVAULT_AUTH_PASSWORD`),
add authentication to these calls (avoid putting a password on the command
line in shared shell history).

```sh
# 1. File seen by the container and login cookies present:
curl -fsS http://<NAS>:8080/api/v1/cookies/status
# Expect: path "/data/cookies.txt", exists true, size > 0, hasLoginCookies true,
#         cookieFileChangedAt updated after the sync.

# 2. Ask YouTube whether the session currently works:
curl -fsS -X POST http://<NAS>:8080/api/v1/cookies/validate
# valid: true            -> session works
# stale: true            -> YouTube rotated/refused the session; re-export
# failed                 -> check could not be made (network/timeout); NOT a
#                           verdict about the cookies, reason is in the response

# 3. Queue state (if tasks were waiting for cookies):
curl -fsS http://<NAS>:8080/api/v1/tasks/queue
# pauseReason "cookie_invalid" should clear after the worker sees the new
# content; "rate_limited"/"bot_check" have other causes.
```

Optional yt-dlp probe on the NAS (if yt-dlp is available on the host or image):

```sh
yt-dlp --cookies /path/to/<data-dir>/cookies.txt \
  --skip-download "https://www.youtube.com/watch?v=<test-video>"
```

It should parse without errors and identify the logged-in session. Do not
print the cookie file itself into issue trackers or logs.

## 5. Manual integration checklist

Record each result for the PR / issue #99 archive (OS, browser version, mount
type):

1. **Native host / provider works** — Windows Chrome extension loads with ID
   `lakdnbdgmfmifeaeppclpjioocmocila`, service-worker console has no
   "native messaging host not found/forbidden"; macOS Safari `--dry-run`
   returns `ok: true`.
2. **Normal login writes file** — client sync reports `written`; on NAS
   `GET /api/v1/cookies/status` shows `exists: true`, `hasLoginCookies: true`;
   file starts with `# Netscape HTTP Cookie File`, contains `#HttpOnly_`
   entries; `POST /api/v1/cookies/validate` returns `valid: true`; local disk
   mode is 0600.
3. **Guest state does not overwrite** — sign out of both YouTube and Google
   (or use a clean browser profile), record `sha256sum <data-dir>/cookies.txt`
   and `stat` mtime, trigger sync:
   - host reports `no_auth_cookies` (extension `lastResult.ok: false`; Safari
     CLI exit 1);
   - hash and mtime unchanged;
   - no `.tmp-*` or `.lock` files in `<data-dir>`.
4. **SMB / network mount** — with `smb_compat_mode: true` (or default if it
   works), trigger two syncs back-to-back: both succeed, no permission errors,
   no leftover `.lock`/`.tmp-*`, hash changes each time, container still reads
   it.
5. **Sanitized logs** — check extension `lastResult` + service-worker console,
   Safari CLI stderr/stdout, host logs, and webhook receiver (if configured):
   no `SID`/`LOGIN_INFO`/cookie value appears; only status, counts, cookie
   names and error codes.

## 6. Troubleshooting

- **`cookies/status` says `exists: false` after sync** — wrong host path
  (client wrote to container path or another directory), or the container
  cannot read the file (permissions; check `docker compose exec api ls -ln
  /data/cookies.txt`).
- **`hasLoginCookies: false`** — export came from a logged-out profile, or
  the browser had no `.youtube.com`/`.google.com` login cookies; check client
  `--dry-run`/`lastResult`.
- **`validate` says `stale`** — Session rotated/invalid; re-login and sync
  again. The old file was valid-shaped but no longer accepted by YouTube.
- **`validate` says `failed`** — Network/timeout/exit issue; this is not a
  cookie verdict. Check container logs / connectivity.
- **`cookieFileChangedAt` doesn't move** — image lacks #98, or the worker sees
  a different path; check `YTVAULT_COOKIES_PATH` and `/api/v1/version`.
- **Temp/lock leftovers on NAS** — a failed rename may leave a `.lock`; the
  host reclaims locks older than 5 minutes automatically. With no host
  running you may delete `cookies.txt.lock` manually. Check the share supports
  rename-over-existing; retry with `smb_compat_mode: true` on the client.
- **Windows rename fails / antivirus holds file** — host retries rename 5
  times; ensure the share is writable and no other process holds
  `cookies.txt`.
- **Security** — never commit/paste `cookies.txt`, never put cookie values in
  webhooks/logs, and restrict the SMB share to the sync user and the YtVault
  container's user. If cookies leak, sign out the account/session to rotate
  credentials.
