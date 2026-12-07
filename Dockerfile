# ── Build stage ────────────────────────────────────────────────────────────────
FROM --platform=$BUILDPLATFORM golang:1.27 AS builder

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
RUN --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \
    --mount=type=cache,target=/var/cache/apt,sharing=locked \
    apt-get update && \
    apt-get install -y --no-install-recommends ffmpeg wget nodejs && \
    pip install --no-cache-dir "yt-dlp[default]" && \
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
