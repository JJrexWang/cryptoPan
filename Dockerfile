# cryptoPan Dockerfile — multi-stage
#
# Local build (single arch):    docker build -t cryptopan:0.5.0 .
# Multi-arch build (buildx):    docker buildx build --platform linux/amd64,linux/arm64 -t cryptopan:0.5.0 --push .
#
# Runtime: alpine 3.20 (~15 MB), no FUSE / no SYS_ADMIN
# v0.4.0+ uses userspace sync daemon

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
LABEL org.opencontainers.image.description="Single-key XOR encryption for cloud drives. Userspace sync daemon."
LABEL org.opencontainers.image.source="https://github.com/jjrex/cryptopan"
LABEL org.opencontainers.image.licenses="MIT"
LABEL org.opencontainers.image.version="0.5.0"

# Runtime deps: ca-certificates, tzdata
# No fuse3 needed — v0.4.0+ uses userspace sync (no /dev/fuse required)
RUN apk add --no-cache ca-certificates tzdata && \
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
USER cryptopan

# Health check
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=10s \
    CMD cryptopan info --config /etc/cryptopan/cryptopan.yaml || exit 1

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
CMD ["sync", "--config", "/etc/cryptopan/cryptopan.yaml"]