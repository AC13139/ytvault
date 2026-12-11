# ── Build stage ────────────────────────────────────────────────────────────────
# Pinned to a patched Go: 1.27.0–1.27.4 carry GO-2026-7049/7051/7052 in
# net/http, and the "1.27" tag floats, so the build would depend on when
# it ran. Bump this when bumping the toolchain.
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS builder

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown

WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags "-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT}" \
    -o /app/ytvault-api ./apps/api && \
CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags "-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT}" \
    -o /app/yd ./apps/cli && \
CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags "-s -w" \
    -o /app/nfoclean ./apps/nfoclean

# ── Runtime stage ──────────────────────────────────────────────────────────────
# Named `runtime` so the workflows can exclude it from the build cache with
# `no-cache-filters: runtime`.
FROM python:3.15-slim AS runtime

# The architecture the image is built for: it picks the Deno binary.
ARG TARGETARCH

# yt-dlp is pinned. Its behaviour decides whether a download works at all, and
# an unpinned install changes with every rebuild (Issue #5). The build asserts
# the version it got, so a surprising resolution fails here and not in
# production.
ARG YTDLP_VERSION=2026.12.06

# The PO token provider plugin. It is inert until a provider is configured
# (YTVAULT_POT_PROVIDER_URL), and the app installs it only then — so the
# default deployment does not depend on it (Issue #29).
ARG BGUTIL_VERSION=2.0.2
ARG BGUTIL_SHA256=a26b980bf6d8e8400d8f21445daa4d8381bf6183d20f0be309391f86b31e27ef

# Deno is the JavaScript runtime yt-dlp needs to solve YouTube's JS challenge.
# Without a usable one, yt-dlp reports every runtime as "unsupported" and the
# web player client dies with "cannot access local variable 'new_player_ytcfg'"
# (Issue #29). The digests are the ones the upstream release publishes; the
# binary is ~96 MB, the archive ~40 MB.
ARG DENO_VERSION=2.9.8
ARG DENO_SHA256_AMD64=e890975bc2549807bbcc0b584ffafda72cc7c93349dd99c80483dd784f6c4609
ARG DENO_SHA256_ARM64=d49596c20b9788cf8f5d8ddf644103d4bde56ed239753f0bdb92ba9361d51905

# ffmpeg: needed by yt-dlp to merge bestvideo+bestaudio streams
#
# Why this layer must never be served from the build cache: BuildKit keys a
# layer on (base image digest + command + args), so a cached `apt-get install`
# pins whatever Debian package versions were current when the layer was first
# built — forever. That is how ac13139/ytvault:latest, rebuilt and pushed on
# 2026-12-06, still shipped ffmpeg 7:7.1.5-0+deb13u1 and CRITICAL
# CVE-2026-135736 (heap out-of-bounds write in the deband filter) even though
# Debian published the fixed 7:7.1.6-0+deb13u1 in trixie-security on
# 2026-12-04. The workflows pass `no-cache-filters: runtime`, so this stage is
# re-resolved against the live mirrors on every build.
#
# apt's package lists and downloaded .debs live in BuildKit cache mounts, which
# are reused between builds but are not part of the image layer — so the old
# `rm -rf /var/lib/apt/lists` step is no longer needed.
# iproute2 provides the `ip` command. A container that has to pick its own
# default gateway (see docker-compose.prod.yml) needs it; the base image
# (python:3.15-slim) does not ship it, so `ip route ...` would fail with
# "ip: not found" and the container would exit 127 on startup.
RUN --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \
    --mount=type=cache,target=/var/cache/apt,sharing=locked \
    apt-get update && \
    apt-get install -y --no-install-recommends ffmpeg wget nodejs unzip iproute2 && \
    pip install --no-cache-dir "yt-dlp[default]==${YTDLP_VERSION}" && \
    if [ "$(yt-dlp --version)" != "${YTDLP_VERSION}" ]; then \
        echo "ERROR: yt-dlp is not ${YTDLP_VERSION}." >&2; \
        echo "       The version is pinned so that a download works the same way on every" >&2; \
        echo "       machine. Refusing to build an image with another version." >&2; \
        exit 1; \
    fi && \
    case "${TARGETARCH}" in \
        amd64) deno_asset=deno-x86_64-unknown-linux-gnu.zip; deno_sha="${DENO_SHA256_AMD64}" ;; \
        arm64) deno_asset=deno-aarch64-unknown-linux-gnu.zip; deno_sha="${DENO_SHA256_ARM64}" ;; \
        *) echo "ERROR: no Deno build for architecture ${TARGETARCH}." >&2; exit 1 ;; \
    esac && \
    wget -q -O /tmp/deno.zip "https://github.com/denoland/deno/releases/download/v${DENO_VERSION}/${deno_asset}" && \
    echo "${deno_sha}  /tmp/deno.zip" | sha256sum -c - && \
    unzip -p /tmp/deno.zip deno > /usr/local/bin/deno && \
    chmod 0755 /usr/local/bin/deno && \
    rm -f /tmp/deno.zip && \
    deno --version && \
    mkdir -p /opt/yt-dlp-plugins && \
    wget -q -O /opt/yt-dlp-plugins/bgutil-ytdlp-pot-provider.zip \
      "https://github.com/Brainicism/bgutil-ytdlp-pot-provider/releases/download/${BGUTIL_VERSION}/bgutil-ytdlp-pot-provider.zip" && \
    echo "${BGUTIL_SHA256}  /opt/yt-dlp-plugins/bgutil-ytdlp-pot-provider.zip" | sha256sum -c - && \
    ffmpeg_version="$(dpkg-query -W -f='${Version}' ffmpeg)" && \
    ffmpeg_upstream="${ffmpeg_version#*:}" && \
    if ! dpkg --compare-versions "$ffmpeg_upstream" ge '7.1.6'; then \
        echo "ERROR: ffmpeg $ffmpeg_version is older than 7.1.6 and is affected by" >&2; \
        echo "       CVE-2026-135736 (heap out-of-bounds write in the deband filter)." >&2; \
        echo "       Debian ships the fix as 7:7.1.6-0+deb13u1 in trixie-security, so the" >&2; \
        echo "       image's apt sources must include that suite. If a local build reused a" >&2; \
        echo "       cached layer, rebuild it without the cache (docker build --no-cache)." >&2; \
        echo "       Refusing to build a vulnerable image." >&2; \
        exit 1; \
    fi

# Run as a non-root user; pre-create /data with correct ownership
RUN useradd -r -u 1000 -m ytvault && \
    mkdir -p /data/downloads && \
    chown -R ytvault:ytvault /data

COPY --from=builder /app/ytvault-api /usr/local/bin/ytvault-api
COPY --from=builder /app/yd /usr/local/bin/yd
COPY --from=builder /app/nfoclean /usr/local/bin/nfoclean

ENV YTVAULT_ADDR=:8080
ENV YTVAULT_DATA_PATH=/data/state.json
ENV YTVAULT_DOWNLOAD_PATH=/data/downloads

VOLUME /data
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://localhost:8080/healthz || exit 1

USER ytvault
CMD ["ytvault-api"]
