#!/usr/bin/env bash
#
# cryptoPan fnOS deployment script (run from Ubuntu workstation)
#
# This SSHes into the fnOS host and deploys docker compose + image.
# fnOS has its own dockerd, so we can use standard docker commands
# (the fnOS app-center UI doesn't support FUSE/cap-add, but we don't
#  need them anyway — v0.4.0+ uses userspace sync).
#
# Usage:
#   FNOS_HOST=jjrex@192.168.99.3 bash deploy/fnos.sh
#   FNOS_HOST=jjrex@fnos.local CRYPTOPAN_CIPHERTEXT_DIR=/vol02/.../cryptopan bash deploy/fnos.sh
#
set -euo pipefail

# -------- Config --------
: "${FNOS_HOST:=jjrex@192.168.99.3}"  # override via env
: "${FNOS_DEPLOY_DIR:=/vol1/@appdata/cryptopan}"
: "${CRYPTOPAN_CIPHERTEXT_DIR:=/vol02/1000-1-49846327/备份盘/cryptopan}"
: "${CRYPTOPAN_PLAINTEXT_DIR:=/vol1/@appdata/cryptopan/vault}"
: "${SSH_PASSWORD:=}"  # only used if ssh-copy-id hasn't been done
IMAGE="ghcr.io/jjrexwang/cryptopan:v0.6.1"

log()  { echo "[$(date +%H:%M:%S)] $*"; }
fail() { log "ERROR: $*" >&2; exit 1; }

# -------- Preflight: SSH connectivity --------
log "Verifying SSH connectivity to $FNOS_HOST"
if ! ssh -o ConnectTimeout=5 -o BatchMode=yes "$FNOS_HOST" true 2>/dev/null; then
    fail "Cannot SSH to $FNOS_HOST (batchmode). Run 'ssh-copy-id $FNOS_HOST' first or set SSH_PASSWORD."
fi
log "  ✅ SSH OK"

# -------- Show config --------
log ""
log "Deployment plan:"
log "  Target:       $FNOS_HOST"
log "  Deploy dir:   $FNOS_DEPLOY_DIR"
log "  Ciphertext:   $CRYPTOPAN_CIPHERTEXT_DIR"
log "  Plaintext:    $CRYPTOPAN_PLAINTEXT_DIR"
log "  Image:        $IMAGE"
log ""

# -------- SSH and run deploy --------
ssh "$FNOS_HOST" bash -s -- \
    "$FNOS_DEPLOY_DIR" \
    "$CRYPTOPAN_CIPHERTEXT_DIR" \
    "$CRYPTOPAN_PLAINTEXT_DIR" \
    "$IMAGE" \
    <<'REMOTE_EOF'
set -euo pipefail

DEPLOY_DIR="$1"
CIPHERTEXT_DIR="$2"
PLAINTEXT_DIR="$3"
IMAGE="$4"

log()  { echo "[$(date +%H:%M:%S)] $*"; }
fail() { echo "ERROR: $*" >&2; exit 1; }

# -------- Preflight on fnOS --------
command -v docker >/dev/null 2>&1 || fail "docker not found on fnOS"
docker compose version >/dev/null 2>&1 || fail "docker compose v2 not found on fnOS"
log "Docker OK: $(docker --version)"
log "Compose OK: $(docker compose version --short)"

# -------- Create deploy dir --------
mkdir -p "$DEPLOY_DIR/secrets"
chmod 700 "$DEPLOY_DIR/secrets"

# -------- Generate master key if missing --------
KEY_FILE="$DEPLOY_DIR/secrets/master.key"
if [ ! -f "$KEY_FILE" ]; then
    log "Generating new master key"
    head -c 32 /dev/urandom | base64 > "$KEY_FILE"
    chmod 600 "$KEY_FILE"
    log ""
    log "================================================================="
    log "  MASTER KEY (BACK THIS UP!):"
    log "    $(cat "$KEY_FILE")"
    log "================================================================="
    log ""
else
    log "Existing master key found at $KEY_FILE"
fi

# -------- Create mount dirs --------
for d in "$CIPHERTEXT_DIR" "$PLAINTEXT_DIR"; do
    if [ ! -d "$d" ]; then
        log "Creating $d"
        sudo mkdir -p "$d" || fail "Could not create $d — check ACL/fnOS permissions"
        # Plaintext dir should be writable by jjrex
        if [ "$d" = "$PLAINTEXT_DIR" ]; then
            sudo chown "$(whoami):$(id -gn)" "$d" || true
        fi
    fi
done

# -------- Write .env --------
cat > "$DEPLOY_DIR/.env" <<EOF
CRYPTOPAN_CIPHERTEXT_DIR=$CIPHERTEXT_DIR
CRYPTOPAN_PLAINTEXT_DIR=$PLAINTEXT_DIR
CRYPTOPAN_KEY_FILE=./secrets/master.key
TZ=Asia/Shanghai
EOF

# -------- Pull image --------
log "Pulling image $IMAGE"
cd "$DEPLOY_DIR"
docker pull "$IMAGE"

# -------- Write compose file --------
cat > "$DEPLOY_DIR/docker-compose.yml" <<'COMPOSE_EOF'
version: "3.8"

services:
  cryptopan:
    image: IMAGE_PLACEHOLDER
    container_name: cryptopan
    restart: unless-stopped

    secrets:
      - master_key

    volumes:
      - type: bind
        source: ${CRYPTOPAN_CIPHERTEXT_DIR}
        target: /ciphertext
        read_only: true
      - type: bind
        source: ${CRYPTOPAN_PLAINTEXT_DIR}
        target: /plaintext

    environment:
      - TZ=${TZ:-UTC}

    command: ["sync", "--config", "/etc/cryptopan/cryptopan.yaml"]

    healthcheck:
      test: ["CMD", "cryptopan", "info", "--config", "/etc/cryptopan/cryptopan.yaml"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 10s

    mem_limit: 256m
    pids_limit: 100

    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"

secrets:
  master_key:
    file: ${CRYPTOPAN_KEY_FILE}
COMPOSE_EOF

# Replace image placeholder
sed -i "s|IMAGE_PLACEHOLDER|$IMAGE|g" "$DEPLOY_DIR/docker-compose.yml"

# -------- Start --------
log "Starting cryptopan"
cd "$DEPLOY_DIR"
docker compose up -d

# -------- Verify --------
sleep 3
if docker compose ps | grep -q "running\|healthy"; then
    log ""
    log "✅ cryptoPan deployed successfully on fnOS"
    log ""
    log "Useful commands (run on fnOS):"
    log "  cd $DEPLOY_DIR && docker compose ps"
    log "  cd $DEPLOY_DIR && docker compose logs -f"
    log "  cd $DEPLOY_DIR && docker compose restart"
    log ""
    log "Plaintext vault: $PLAINTEXT_DIR"
    log "Ciphertext:      $CIPHERTEXT_DIR"
    log ""
    log "Auto-start: docker compose restart: unless-stopped"
    log "(For boot persistence, add 'cd $DEPLOY_DIR && docker compose up -d'"
    log " to fnOS Scheduled Tasks → Boot)"
else
    log "❌ Container did not start. Logs:"
    docker compose logs --tail 30
    exit 1
fi
REMOTE_EOF

log ""
log "✅ fnOS deployment complete"
log "Master key was displayed above — back it up!"