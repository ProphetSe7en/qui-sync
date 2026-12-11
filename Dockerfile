# qui-sync — multi-stage build
# Runs the HTTP server (cmd/server/) on port 6070.
# PUID/PGID/UMASK env vars honoured by the entrypoint so host-owned files
# don't end up root-owned.

FROM golang:1.27-alpine AS builder

WORKDIR /src

# Bundle the cronstrue client-side cron-to-human library into the static
# assets before `go build` captures them into the embed.FS. Doing this
# in the builder stage (not at runtime) means the final image has no
# network dependency — cronstrue is version-pinned and ships inside.
RUN apk add --no-cache wget

COPY go.mod go.sum* ./
RUN go mod download

COPY . .

# The checksum matches dist/cronstrue.min.js in the npm tarball for 2.50.0, so a
# tampered CDN copy fails the build instead of shipping.
RUN wget -q -O ui/static/js/cronstrue.min.js \
    "https://cdn.jsdelivr.net/npm/cronstrue@2.50.0/dist/cronstrue.min.js" && \
    echo "970ae0daaa81c0e9bfcfb912f5d18b8f38066275c8133f447e0f79ecfb1d3a7e  ui/static/js/cronstrue.min.js" | sha256sum -c -

RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/qui-sync-server ./cmd/server

# -----------------------------------------------------------------------------

FROM alpine:3.24

# Runtime deps: ca-certificates (HTTPS to Qui), git (for sync subscriptions),
# tzdata (timestamps in changelog), su-exec (drop privileges in entrypoint).
# apk upgrade pulls Alpine security fixes published since the base tag.
RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates git tzdata su-exec tini && \
    addgroup -g 100 users 2>/dev/null || true && \
    adduser -u 99 -G users -D -H -s /sbin/nologin nobody 2>/dev/null || true

COPY --from=builder /out/qui-sync-server /usr/local/bin/qui-sync-server
COPY entrypoint.sh                       /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh

VOLUME ["/config", "/data"]
WORKDIR /config

EXPOSE 6070

ENV PUID=99 \
    PGID=100 \
    UMASK=002

# Healthcheck — hits the auth-public /api/health endpoint owned by
# Server.RegisterRoutes. busybox wget ships with the Alpine base image
# (no extra apk install needed). Port hardcoded to 6070 since CMD is too;
# if a configurable port lands later, switch to ${PORT}-style template
# matching clonarr's pattern.
HEALTHCHECK --interval=30s --timeout=5s --retries=3 \
  CMD wget -qO- http://localhost:6070/api/health || exit 1

# tini runs as PID 1 and reaps processes git leaves behind (a helper
# killed on a timeout, a background gc); the server would not.
ENTRYPOINT ["/sbin/tini", "--", "/usr/local/bin/entrypoint.sh"]
CMD ["--addr", ":6070", "--config", "/config/config.yml"]
