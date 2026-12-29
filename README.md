# YtVault

Self-hosted YouTube archive system. Add channels, playlists, or individual videos — YtVault indexes them, schedules recurring scans, and downloads everything to your own storage.

[![CI](https://github.com/AC13139/ytvault/actions/workflows/ci.yml/badge.svg)](https://github.com/AC13139/ytvault/actions/workflows/ci.yml)
[![CodeQL](https://github.com/AC13139/ytvault/actions/workflows/codeql.yml/badge.svg)](https://github.com/AC13139/ytvault/actions/workflows/codeql.yml)
[![Security](https://github.com/AC13139/ytvault/actions/workflows/security.yml/badge.svg)](https://github.com/AC13139/ytvault/actions/workflows/security.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/AC13139/ytvault/badge)](https://api.securityscorecards.dev/projects/github.com/AC13139/ytvault)
[![License: GPL-3.0](https://img.shields.io/badge/License-GPL--3.0-blue.svg)](LICENSE)
[![Docker](https://img.shields.io/docker/pulls/ac13139/ytvault?logo=docker)](https://hub.docker.com/r/ac13139/ytvault)

## Screenshots

| Sources | Add New Source |
|---------|---------------|
| ![Sources](screenshots/sources.png) | ![Create](screenshots/create.png) |

| Media Library | Settings |
|---------------|----------|
| ![Media](screenshots/media.png) | ![Settings](screenshots/settings.png) |

## Features

- **Sources** — add YouTube channels, playlists, or single videos by URL
- **Collections** — group individual videos into custom local playlists
- **YouTube search** — search YouTube directly from the app to discover content
- **Indexing** — scans a source with `yt-dlp` and stores all video metadata
- **Downloading** — downloads video+audio merged to MP4 via `ffmpeg`
- **Interrupted downloads** — a download that is cut off keeps the bytes it fetched; the task continues from them on its own (up to *Max resume times*, three by default) or on demand with **Resume**. A task that continues goes to the front of the download queue, so it does not wait behind everything that was queued after it. The queue is rebuilt when the app starts, so a restart does not lose the tasks that were waiting for their turn. A download that stops fetching bytes altogether is cancelled by a watchdog after the stall timeout and continues from them
- **Refused sessions** — when YouTube refuses the session as a bot, the queue pauses for a few minutes and the task is tried again afterwards (up to *Max bot-check retries*, three by default). A block that lasts a few minutes is not a failure, and the videos that failed during it often go through after it
- **Stale cookies** — the account cookies the browser rotated are no longer accepted. The app says so instead of blaming the video, and the download is tried once more as a guest: a video that anybody may watch is fetched that way, and only a video that really needs the account waits for a new export. The queue goes on either way. The check of the cookies is a hint, not a gate: when it cannot be made (an exit where YouTube cannot be reached), the app says what failed and the queue keeps working. The tasks that wait for the cookies go on when the file is exported again (including a file replaced outside the app: the worker watches its content, not just its timestamp), or when you press **I confirmed the cookies are new**
- **Scheduler** — set per-source intervals (1h–1 week); auto-download newly found videos
- **Media management** — pin videos, per-source retention policies, auto-cleanup
- **Series mode (Emby / Jellyfin)** — organize downloads as TV shows: `Series/<name>/Season …/` folders, `tvshow.nfo` + episode `.nfo` metadata, thumbnails, year/month/week seasons, stable date-based episode numbers, and a one-time migration for existing libraries
- **Themes** — YouTube 2026 (dark/light) and Classic Obsidian Glass (dark/light)
- **Web UI** — sidebar navigation, video thumbnails, responsive design
- **REST API** — full HTTP API for scripting and automation
- **Persistent storage** — JSON state file + download directory; survives restarts

---

## Installation

> **Docker is the recommended way to run YtVault.** The image includes all dependencies (yt-dlp, ffmpeg, Node.js, Python) pre-configured and supports `linux/amd64` and `linux/arm64`.
>
> **Tip:** For production use, pin a specific version tag (e.g. `ac13139/ytvault:1.5.3`) instead of `:latest`. The `:latest` tag updates on every commit to `main` and is also rebuilt weekly so base images and `yt-dlp` stay current — it may contain unreleased changes.

### Docker Compose (recommended)

```yaml
# docker-compose.yml
services:
  ytvault:
    image: ac13139/ytvault:1.5.3  # pin version for stability; use :latest for newest
    ports:
      - "${YTVAULT_PORT:-8080}:8080"
    volumes:
      - ./data:/data
    restart: unless-stopped
```

```bash
docker compose up -d
```

Open **http://localhost:8080** in your browser.

To pin a specific version:

```yaml
image: ac13139/ytvault:1.5.3
```

To use a custom port, create a `.env` file:

```bash
# .env
YTVAULT_PORT=9090
```

#### Choosing the default gateway

`docker-compose.prod.yml` lets the container pick its own default gateway —
useful when YouTube blocks the address the container would otherwise egress
from. Set it in `.env`:

```bash
# .env
YTVAULT_GATEWAY=192.168.1.1
```

The gateway has to be on-link for the container, so this needs a network
attached to your LAN (a **macvlan** network works; a plain bridge does not).
When the address cannot be reached, the container keeps the route Docker gave
it and logs a warning instead of starting without a route.

### Docker Run

```bash
docker run -d \
  --name ytvault \
  -p 8080:8080 \
  -v ./data:/data \
  --restart unless-stopped \
  ac13139/ytvault:latest
```

### Alternative: Build from Source

```bash
git clone https://github.com/AC13139/ytvault.git
cd ytvault
docker compose up --build -d
```

### Alternative: Run without Docker

**Prerequisites:** Go 1.26+, `yt-dlp`, `ffmpeg`, and `nodejs` on your PATH.

```bash
pip install "yt-dlp[default]"     # or: brew install yt-dlp
brew install ffmpeg nodejs        # or: apt install ffmpeg nodejs
go run ./apps/api
```

---

## YouTube Cookies (Required)

> **YouTube blocks automated downloads with bot detection.** You must provide cookies from a **logged-in** YouTube browser session. Without login cookies, most operations will fail with "Sign in to confirm you're not a bot" or "requires authentication" errors.

### How to Get Cookies

**Chrome / Edge / Brave / Arc (Chromium browsers):**

1. Install [Get cookies.txt LOCALLY](https://chromewebstore.google.com/detail/get-cookiestxt-locally/cclelndahbckbenkjhflpdbgdldlbecc) extension
2. Go to [youtube.com](https://www.youtube.com) and **make sure you are logged in**
3. Click the extension icon → Export → save the file

> The extension is the only way on **Windows**: Chrome 127+ encrypts the login
> cookies with App-Bound Encryption (`v20`), which yt-dlp cannot decrypt —
> `--cookies-from-browser chrome` fails there with "Failed to decrypt with
> DPAPI", even as Administrator. The extension reads the cookies inside the
> browser, so it is unaffected. On macOS and Linux `--cookies-from-browser
> chrome` still works.

**Firefox:**

1. Install [cookies.txt](https://addons.mozilla.org/en-US/firefox/addon/cookies-txt/) add-on
2. Go to [youtube.com](https://www.youtube.com) and **make sure you are logged in**
3. Click the add-on → "Current Site" → save the file

**Safari (macOS):**

1. Install yt-dlp locally: `brew install yt-dlp`
2. Run: `yt-dlp --cookies-from-browser safari --cookies cookies.txt --skip-download https://www.youtube.com`
3. This generates a `cookies.txt` file in the current directory

> **Automatic periodic export:** see [`cookie-sync/README.md`](cookie-sync/README.md)
> for the v1 MV3 extension + Native Messaging host (Chrome / Edge / Brave / Firefox)
> and the macOS Safari `Cookies.binarycookies` local provider that write fresh
> cookies to the YtVault cookie path atomically. Environment guides:
> [Windows + Chrome](cookie-sync/docs/WINDOWS-CHROME.md),
> [macOS + Safari](cookie-sync/docs/MACOS-SAFARI.md),
> [NAS / YtVault](cookie-sync/docs/NAS-YTVAULT.md).

### Upload Cookies

**Option A — Upload via Web UI (easiest):**

1. Open YtVault in your browser → go to the **Cookies** tab
2. Upload the `cookies.txt` file or paste its content
3. Click **Save Cookies** — validation runs automatically

**Option B — Copy to data directory:**

1. Copy `cookies.txt` to the `data/` directory on the host
2. Restart the container: `docker compose restart`

**Option C — Upload via API:**

```bash
curl -X POST http://localhost:8080/api/v1/cookies \
  --data-binary @cookies.txt \
  -H 'Content-Type: text/plain'

curl -X POST http://localhost:8080/api/v1/cookies/validate
```

### Notes

- Cookies must be from a **logged-in** session — visitor-only cookies will not work
- Cookies can be exported from **any machine** — they're not tied to the server
- Cookies expire over time (weeks to months) — re-export when downloads start failing
- For **age-restricted videos**: verify your age at [myaccount.google.com/birthday](https://myaccount.google.com/birthdayinfo), then re-export cookies
- The Cookies tab shows validation status and warns when login cookies are missing

---

## Web UI Guide

### Sources

The home page. Manage your YouTube sources.

- **+ Create** — add a new source by URL or search YouTube by keywords
- Each source card shows: title, type badge, URL, download progress bar
- **Type filter** — show only channels, playlists, videos, or collections
- **Sort** — by title (A–Z / Z–A) or by creation date (newest / oldest)
- **Reindex** — scan for new videos (with optional date filter)
- **Schedule** — set up recurring auto-scan (channel/playlist only)
- **Retention** — set per-source cleanup policy (delete old downloaded media)
- **Clean up** — manually run retention cleanup
- **Series** — migrate this source's existing downloads into the series layout (shows a preview first; moves files on disk)
- **View** — jump to the Media tab filtered to this source

### Media Library

Browse all indexed videos with thumbnails.

- **Download All** — start downloads for the pending/failed/missing media shown on the current page (respects the source, status and search filters)
- **Filter by source** and **filter by status** (Pending / Downloading / Done / Failed / Missing) — failed items show their latest failure reason
- **Search titles** — type to narrow the list down to videos whose title contains the text
- **Sort** — by download or upload time (newest / oldest), title (A–Z / Z–A), or duration (longest / shortest)
- **Pin** (star icon) — protect a video from auto-cleanup
- **Download** / **Retry** / **Re-download** — per-video actions based on status
- Click the media info area to **copy the file path** to clipboard
- Metadata shown: channel, duration, file size, upload date, download date

### Tasks

Monitor all index and download operations.

- **Start** — manually start a queued task
- **Stop** — cancel a running task (kills the yt-dlp process)
- **Retry** — re-queue a failed task, downloading it from the start
- **Resume** — continue a download that was cut off, from the bytes it already fetched (only offered when there are partial files)
- **Stop running** / **Retry failed** / **Clear completed** — bulk actions on the tasks shown on the current page (respects the status filter)
- Filter by status (Queued / Running / Succeeded / Failed)
- Sort by created, updated or entry title
- The title counts down to the next queued task while the queue waits for the download interval
- Hover over a failed task's "details" link to see the error, click to copy

### Schedules

Overview of recurring scan schedules.

- Inline editing: change interval, date filter, or auto-download — saves automatically
- **Start / Pause** — enable or disable a schedule without removing it
- Shows last run and next run times

### Cookies

Manage YouTube authentication cookies.

- Status indicator: Valid (green) / Expired (amber) / Missing (red), and *Check failed* when the check could not be made — that is not a verdict about the cookies, and the reason is shown below the buttons
- Upload via file picker or paste
- **Test Now** — validates cookies against YouTube
- **I confirmed the cookies are new** — releases the tasks that wait for new cookies, for the case that the check cannot tell that they work again
- Browser-specific setup guides built in

### Settings

Configure download behavior and appearance.

- **Theme** — YouTube 2026 or Classic Obsidian Glass
- **Dark/Light** — toggle via moon/sun button in sidebar
- **Folder name** / **File name** — download path templates
- **Playlist overrides** — use playlist name as folder, playlist index in filename
- **Video quality** — Best MP4, Best any, 1080p, 720p, Audio only
- **Max concurrent downloads** — 1 to 5 parallel downloads
- **Download interval** — the gap between two yt-dlp runs (5 seconds to 10 minutes). A longer interval means fewer requests per hour and a session that is less likely to get rate-limited
- **Max resume times** — how often a download that was cut off continues on its own (1 to 10, default 3). A task that continues goes to the front of the queue, so it does not wait behind everything that was queued after it
- **Max bot-check retries** — how often a task that YouTube refused as a bot is put back into the queue after the session has cooled down (1 to 10, default 3). The task is given up after that, so a session that is refused over and over is not talked to for ever. The same limit counts the tasks that wait for new cookies
- **Stall timeout** — how long a download may fetch no new bytes before the watchdog cancels it (3 to 120 minutes, default 10). The task keeps the bytes it already has and continues from them; a download that is merely slow is left alone
- **Adaptive download interval** — on by default. The interval is multiplied when the recent download attempts fail often (×2 above 5%, ×4 above 30%, over the last 20 attempts by default); only transfers that broke off, stalled downloads and captchas count as failures — rate limits, bot checks, stale cookies and videos that are gone or lack the format have other reasons and stay out of the window
- **Default retention** — global cleanup policy (per-source can override)

---

## Configuration

All settings are environment variables:

| Variable | Default | Description |
|---|---|---|
| `YTVAULT_ADDR` | `:8080` | Listen address |
| `YTVAULT_DATA_PATH` | `/data/state.json` | State file path |
| `YTVAULT_DOWNLOAD_PATH` | `/data/downloads` | Download directory |
| `YTVAULT_COOKIES_PATH` | `/data/cookies.txt` | Path to cookies file |
| `YTVAULT_AUTH_USER` | *(unset)* | HTTP Basic auth user. Requires `YTVAULT_AUTH_PASSWORD` too |
| `YTVAULT_AUTH_PASSWORD` | *(unset)* | HTTP Basic auth password. Requires `YTVAULT_AUTH_USER` too |
| `YTVAULT_POT_PROVIDER_URL` | *(unset)* | A PO token provider, e.g. `http://bgutil:4416`. Optional — see below |

**CLI:**

| Variable | Default | Description |
|---|---|---|
| `YTVAULT_API` | `http://127.0.0.1:8080` | API base URL |
| `YTVAULT_AUTH_USER` | *(unset)* | Username for HTTP Basic auth |
| `YTVAULT_AUTH_PASSWORD` | *(unset)* | Password for HTTP Basic auth |

---

## PO Token Provider (optional)

YouTube's player API asks for a **PO token** before it hands out a video.
Without one, every download ends in

```
ERROR: [youtube] <id>: Sign in to confirm you're not a bot.
```

which is not a problem with the cookies: the session is authenticated, the
player API is not. yt-dlp cannot get the token by itself — its own way of
doing so needs the web player client, which is blocked by the same check.

A **PO token provider** is a small service that does it. It is optional:
without one the app behaves exactly as before, and nothing is added to the
image's behaviour. When one is configured and answers, the app points
yt-dlp at it.

```yaml
services:
  api:
    image: ac13139/ytvault:1.5.3
    environment:
      YTVAULT_POT_PROVIDER_URL: http://bgutil:4416
    # ...

  bgutil:
    image: brainicism/bgutil-ytdlp-pot-provider:2.0.2
    restart: unless-stopped
```

The app checks the provider when it starts and again before a download (at
most every five minutes). A provider that does not answer is ignored: the
downloads carry on without a token, and the log says so.

---

## Pinned Build Dependencies

The image carries two dependencies whose version decides whether a download
works at all. Both are pinned in the `Dockerfile`, and the build asserts them:

| Dependency | Pinned as | Why it is pinned |
|---|---|---|
| `yt-dlp` | `ARG YTDLP_VERSION` | Its behaviour decides whether YouTube lets a download through. An unpinned install changes with every rebuild, so "it worked yesterday" cannot be reproduced |
| `Deno` | `ARG DENO_VERSION` + `ARG DENO_SHA256_AMD64` / `ARG DENO_SHA256_ARM64` | The JavaScript runtime yt-dlp needs to solve YouTube's JS challenge. Without one, every runtime is reported as *unsupported* and the web player client dies with `cannot access local variable 'new_player_ytcfg'` |

The build fails when the installed yt-dlp is not the pinned version, or when
the Deno archive does not match its digest.

**Upgrading either of them** is a deliberate step, not a side effect of a
rebuild:

1. Open a pull request that changes the `ARG` in the `Dockerfile` (and the
   digests, from the upstream release).
2. The build's assertions prove the image carries exactly that version.
3. Run the checks below before merging.
4. Note the old → new version in the release notes.

**Checks to run before merging a bump:**

```bash
# the versions the image actually carries
docker compose exec ytvault yt-dlp --version
docker compose exec ytvault deno --version

# yt-dlp must find a usable JS challenge provider ("deno (available)")
docker compose exec ytvault yt-dlp --verbose --skip-download \
    "https://www.youtube.com/watch?v=<id>" 2>&1 \
  | grep -E "JS runtimes|JS Challenge Providers|PO Token Providers"
```

---

## CLI Usage

```bash
go run ./apps/cli <command>
```

**Commands:**

```bash
yd health                                # check server health
yd version                               # show the build
yd source list                           # list all sources
yd source add video    <url>             # add a video source
yd source add playlist <url>             # add a playlist source
yd source add channel  <url>             # add a channel source
yd task list                             # list all tasks
yd task run <task_id>                    # stub-complete a queued task
yd media reorganize [--dry-run]          # one-time migration into series layout (all sources)
yd media reorganize --source <id>        # migrate a single source
```

The CLI ships in the container image, so it can be run where the library
lives:

```bash
docker compose exec ytvault yd media reorganize --dry-run
```

It talks to the API at `YTVAULT_API`, which defaults to
`http://127.0.0.1:8080` — the API in the same container.

---

## Media Library Cleanup

`nfoclean` finds the episode metadata a media server misreads and repairs it:

```bash
# report only — nothing on disk changes
nfoclean --root /downloads --state /data/state.json

# move the unused files out of the library
nfoclean --root /downloads --state /data/state.json \
          --quarantine /data/nfo-quarantine --apply
```

It ships in the container image, so it can be run where the library lives:

```bash
docker compose exec ytvault nfoclean --root /downloads --state /data/state.json \
          --quarantine /data/nfo-quarantine
```

- An NFO whose video is gone is **moved** into the quarantine directory, which
  mirrors the library's layout. Nothing is ever deleted, so a file can be put
  back by hand.
- An NFO that lost its episode number is given the number the state knows. The
  rest of the file — the plot, the actors — is left as the media server wrote
  it.
- An NFO the state cannot vouch for is only reported, never rewritten.

---

## API Reference

### Sources

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/sources` | List all sources |
| `POST` | `/api/v1/sources` | Add a source |
| `DELETE` | `/api/v1/sources/{id}` | Remove a source (cascades) |
| `GET` | `/api/v1/sources/{id}/media` | List media items for a source |
| `POST` | `/api/v1/sources/{id}/reindex` | Start a new index task |
| `POST` | `/api/v1/sources/{id}/download-all` | Download all pending media for a source |
| `PUT` | `/api/v1/sources/{id}/retention` | Set retention policy |
| `GET` | `/api/v1/sources/{id}/cleanup-preview` | Preview cleanup |
| `POST` | `/api/v1/sources/{id}/cleanup` | Run cleanup |
| `GET` | `/api/v1/sources/{id}/series` | Get the source's series settings |
| `PUT` | `/api/v1/sources/{id}/series` | Set series override (`null` body = inherit global) |
| `PUT` | `/api/v1/sources/{id}/series-title` | Rename the series display name |
| `GET` | `/api/v1/sources/{id}/series/plan` | Preview the planned series layout (read-only) |

### Collections

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/collections` | List all collections |
| `POST` | `/api/v1/collections` | Create a new collection |
| `POST` | `/api/v1/collections/{id}/items` | Add a video to a collection |

### Media

| Method | Path | Description |
|---|---|---|
| `POST` | `/api/v1/media/{id}/download` | Download a single media item |
| `POST` | `/api/v1/media/{id}/retry` | Retry a failed download |
| `POST` | `/api/v1/media/{id}/pin` | Toggle pin status |
| `DELETE` | `/api/v1/media/{id}` | Remove media (deletes file) |
| `POST` | `/api/v1/media/download-all-pending` | Download all pending/failed (`source`, `all=1`, or JSON `{"ids":[...]}`) |
| `GET` | `/api/v1/media/reorganize/preview?sourceId=` | Preview the one-time series migration (`sourceId` optional = all sources) |
| `POST` | `/api/v1/media/reorganize` | Start the one-time series migration task: `{"sourceId":"","dryRun":false}` |

### Tasks

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/tasks` | List all tasks |
| `GET` | `/api/v1/tasks/queue` | Queue state: queued/running counts, when the next download starts, and why the queue is paused (`pauseReason`: `rate_limited`, `bot_check` or `cookie_invalid` — the last one means that every task that waits is waiting for new cookies) |
| `POST` | `/api/v1/tasks/{id}/start` | Start a queued task |
| `POST` | `/api/v1/tasks/{id}/cancel` | Cancel a running task |
| `POST` | `/api/v1/tasks/{id}/retry` | Retry a failed task (from the start) |
| `POST` | `/api/v1/tasks/{id}/resume` | Continue a failed download from the bytes it already fetched (queued at the front of the download queue) |
| `POST` | `/api/v1/tasks/{id}/run` | Stub-complete a task (legacy/testing) |
| `POST` | `/api/v1/tasks/{id}/execute` | Execute with mode: `stub` or `fail_stub` |
| `DELETE` | `/api/v1/tasks/{id}` | Remove a completed task |
| `DELETE` | `/api/v1/tasks` | Clear all completed tasks (optional JSON `{"ids":[...]}`) |
| `POST` | `/api/v1/tasks/stop-all` | Cancel all running tasks (optional JSON `{"ids":[...]}`) |
| `POST` | `/api/v1/tasks/retry-failed` | Retry all failed tasks (a task with partial files continues from them; optional JSON `{"ids":[...]}`) |

### Schedules

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/schedules` | List all schedules |
| `GET` | `/api/v1/sources/{id}/schedule` | Get schedule for a source |
| `POST` | `/api/v1/sources/{id}/schedule` | Create or update schedule |
| `DELETE` | `/api/v1/sources/{id}/schedule` | Remove schedule |

### Cookies

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/cookies/status` | Cookie file status + validation (`cookieFileChangedAt` says when the worker last saw the file content change, including a replacement made outside the app) |
| `POST` | `/api/v1/cookies` | Upload cookies (file or raw text) |
| `DELETE` | `/api/v1/cookies` | Delete cookies file |
| `POST` | `/api/v1/cookies/validate` | Validate cookies against YouTube (`stale` says the cookies are rotated, `failed` says the check could not be made — then `valid` is not in the answer at all, because the check says nothing about the cookies) |
| `POST` | `/api/v1/cookies/assume-valid` | Release the tasks that wait for new cookies (you say that the cookies are new) |

### Config & Search

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/config` | Get current config |
| `PUT` | `/api/v1/config` | Update config (partial update: omitted fields are preserved) |
| `GET` | `/api/v1/youtube/search?q=keywords` | Search YouTube |
| `GET` | `/api/v1/youtube/probe?url=URL` | Diagnostic: test index a URL |
| `GET` | `/healthz` | Health check |

---

## Supported YouTube URL Formats

| Kind | Example URLs |
|---|---|
| Channel | `https://www.youtube.com/@Handle` |
| Channel | `https://www.youtube.com/channel/UCxxxxxx` |
| Playlist | `https://www.youtube.com/playlist?list=PLxxxxxx` |
| Video | `https://www.youtube.com/watch?v=xxxxxxx` |
| Video | `https://youtu.be/xxxxxxx` |

---

## Project Structure

```
apps/
  api/        HTTP server entry point
  cli/        CLI client
internal/
  api/        HTTP handlers and Web UI
  models/     shared data types
  scheduler/  background schedule runner
  store/      JSON state persistence
  worker/     async task executor (yt-dlp)
  yt/         YouTube URL normalisation
  ytdlp/      yt-dlp wrapper (index, download, search)
```

---

## Security

> ⚠️ **YtVault has no authentication by default.** Every API endpoint —
> including destructive ones like creating sources, triggering downloads, and
> uploading cookies — is open to anyone who can reach the port.
>
> **Turn it on.** Set `YTVAULT_AUTH_USER` and `YTVAULT_AUTH_PASSWORD` to put
> the whole API behind HTTP Basic auth. The browser prompts once and the web
> UI needs no changes; the CLI picks up the same two variables. `/healthz`
> stays open so container healthchecks keep working.
>
> ```
> environment:
>   YTVAULT_AUTH_USER: admin
>   YTVAULT_AUTH_PASSWORD: choose-a-long-random-password
> ```
>
> Without it, **run YtVault on a trusted network only** — do not expose port
> 8080 to the internet. Put it behind an authenticating reverse proxy
> (Caddy/nginx/Traefik) with TLS, bind it to localhost with
> `YTVAULT_ADDR=127.0.0.1:8080`, or reach it over a VPN.

Your `cookies.txt` is a **logged-in YouTube session** — treat it as a password.

Full details, the security model, and the reporting process are in
**[SECURITY.md](SECURITY.md)**.

### Reporting without leaking your network

This repository is public, so every issue, pull request and comment is public.
Please do not paste real infrastructure details into them.

- Use the **symbolic tokens** instead of the values behind them:
  `${PRIMARY_HOST}`, `${NAS_IP}`, `${DEFAULT_GATEWAY}`, `${DATA_ROOT}`,
  `${MONITOR_HOME}`.
- Use **repo-relative paths** (`cookie-sync/docs/NAS-YTVAULT.md`), never
  absolute local paths.
- Documentation examples use the RFC 5737 ranges `192.0.2.0/24`,
  `198.51.100.0/24` and `203.0.113.0/24`.
- Never include API tokens, cookies, MAC addresses, media filenames or video
  IDs.
- Scrub stack traces before pasting them — keep the error class and the
  repo-relative symbol that failed.

A `PreToolUse` hook (`.claude/hooks/gh_sanitize_guard.py`) blocks GitHub
writes that contain any of the above, and CI runs the same rules over the
tracked files.

### Automated security checks

Every push and pull request runs:

| Check | Tool |
|---|---|
| Static analysis | [CodeQL](https://github.com/github/codeql) (`security-extended`) |
| Known vulnerabilities | [`govulncheck`](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck) |
| Dependency review | [`dependency-review-action`](https://github.com/actions/dependency-review-action) |
| Formatting / vet / tests | `gofmt`, `go vet`, `go test -race` |
| Dependency updates | [Dependabot](https://docs.github.com/en/code-security/dependabot) (Actions, Docker, Go) |
| Container image CVEs | [Trivy](https://github.com/aquasecurity/trivy) scan of the published image |
| Secret detection | [Secret scanning](https://docs.github.com/en/code-security/secret-scanning) + push protection |
| Supply-chain posture | [OpenSSF Scorecard](https://github.com/ossf/scorecard) |

Report vulnerabilities privately via
[GitHub Security Advisories](https://github.com/AC13139/ytvault/security/advisories/new) — please don't open a public issue.

---

## Acknowledgments

YtVault is built on these open-source projects:

- [yt-dlp](https://github.com/yt-dlp/yt-dlp) — video extraction (Unlicense)
- [FFmpeg](https://github.com/FFmpeg/FFmpeg) — media processing (GPL-2.0-or-later)
- [Go](https://github.com/golang/go) — language and runtime (BSD-3-Clause)
- [Node.js](https://github.com/nodejs/node) — JavaScript runtime for yt-dlp (MIT)
- [Python](https://github.com/python/cpython) — runtime for yt-dlp (PSF-2.0)

## License

YtVault is licensed under the [GNU General Public License v3.0](LICENSE).
