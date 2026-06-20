# cryptoPan Dockerfile — multi-stage
#
# Local build (single arch):    docker build -t cryptopan:v0.6.1 .
# Multi-arch build (buildx):    docker buildx build --platform linux/amd64,linux/arm64 -t cryptopan:v0.6.1 --push .
#
# Runtime: alpine 3.20 (~15 MB), no FUSE / no SYS_ADMIN
# v0.4.0+ uses userspace sync daemon
# v0.6.0+ includes built-in web UI (cryptopan serve)

# ============ Stage 1: build ============
FROM golang:1.23-alpine AS build

# Build deps
RUN apk add --no-cache git ca-certificates

WORKDIR /src

# Cache modules
COPY go.mod go.sum ./
RUN go mod download && go mod verify

# Build static binary (no CGO, so the alpine runtime works)
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -buildid=" \
    -o /out/cryptopan \
    ./cmd/cryptopan

# Smoke test
RUN /out/cryptopan version

# ============ Stage 2: runtime ============
FROM alpine:3.20 AS runtime

# Metadata
LABEL org.opencontainers.image.title="cryptoPan"
LABEL org.opencontainers.image.description="Single-key XOR encryption for cloud drives. Userspace sync daemon + web UI."
LABEL org.opencontainers.image.source="https://github.com/jjrex/cryptopan"
LABEL org.opencontainers.image.licenses="MIT"
LABEL org.opencontainers.image.version="0.6.0"

# Runtime deps: ca-certificates, tzdata, wget (for healthcheck)
# No fuse3 needed — v0.4.0+ uses userspace sync (no /dev/fuse required)
RUN apk add --no-cache ca-certificates tzdata wget && \
    addgroup -S cryptopan && \
    adduser -S -G cryptopan -h /var/lib/cryptopan -s /sbin/nologin cryptopan

# Copy binary
COPY --from=build /out/cryptopan /usr/local/bin/cryptopan

# Default config and entrypoint
RUN mkdir -p /etc/cryptopan /var/log/cryptopan && \
    chown -R cryptopan:cryptopan /var/log/cryptopan
COPY deploy/docker/cryptopan.yaml /etc/cryptopan/cryptopan.yaml
COPY deploy/docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh

WORKDIR /var/lib/cryptopan
# Run as root inside the container. v0.4.0+ sync daemon doesn't use FUSE,
# so non-root isn't required. Running as root lets the daemon write to
# bind-mounted host directories regardless of the host uid.
USER root

# Expose web UI port (v0.6.0+)
EXPOSE 8080

# Health check uses the web UI's /healthz endpoint (no auth)
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=10s \
    CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
# Default CMD: run sync daemon + web UI together
CMD ["serve", "--config", "/etc/cryptopan/cryptopan.yaml"]