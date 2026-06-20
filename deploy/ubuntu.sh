#!/usr/bin/env bash
#
# cryptoPan Ubuntu deployment script
#
# What this does:
#   1. Verify docker / docker compose installed
#   2. Create /opt/cryptopan (compose file + secrets)
#   3. Generate master key (if not present)
#   4. Pull image
#   5. Install systemd unit (auto-start)
#   6. Start container
#
# Idempotent: safe to re-run.
set -euo pipefail

# -------- Config --------
DEPLOY_DIR="/opt/cryptopan"
SECRETS_DIR="${DEPLOY_DIR}/secrets"
KEY_FILE="${SECRETS_DIR}/master.key"
IMAGE="ghcr.io/jjrexwang/cryptopan:v0.6.1"

# Defaults (override via env or interactive prompt)
: "${CRYPTOPAN_CIPHERTEXT_DIR:=/mnt/cloud/webdav-mount/cryptopan}"
: "${CRYPTOPAN_PLAINTEXT_DIR:=/home/jjrex/cryptopan-vault}"

# -------- Helpers --------
log()  { echo "[$(date +%H:%M:%S)] $*"; }
fail() { log "ERROR: $*" >&2; exit 1; }

# -------- 1. Preflight --------
command -v docker >/dev/null 2>&1 || fail "docker not installed. Install: https://docs.docker.com/engine/install/ubuntu/"
docker compose version >/dev/null 2>&1 || fail "docker compose v2 not installed. Install docker-compose-plugin."

log "Docker OK: $(docker --version)"
log "Compose OK: $(docker compose version --short)"

# -------- 2. Deploy directory --------
if [ ! -d "$DEPLOY_DIR" ]; then
    log "Creating $DEPLOY_DIR"
    sudo mkdir -p "$DEPLOY_DIR"
    sudo chown "$USER:$USER" "$DEPLOY_DIR"
fi
mkdir -p "$SECRETS_DIR"
chmod 700 "$SECRETS_DIR"

# -------- 3. Master key --------
if [ ! -f "$KEY_FILE" ]; then
    log "Generating new master key at $KEY_FILE"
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

# -------- 4. Source/mount directories --------
for var in CRYPTOPAN_CIPHERTEXT_DIR CRYPTOPAN_PLAINTEXT_DIR; do
    val="${!var}"
    if [ ! -d "$val" ]; then
        log "Creating $val (directory did not exist)"
        sudo mkdir -p "$val"
        if [[ "$var" == *PLAINTEXT* ]]; then
            sudo chown "$USER:$USER" "$val"
        fi
    fi
done

# -------- 5. Compose files --------
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

if [ ! -f "$DEPLOY_DIR/docker-compose.yml" ]; then
    log "Copying docker-compose.yml to $DEPLOY_DIR"
    cp "$REPO_ROOT/docker-compose.yml" "$DEPLOY_DIR/"
fi
if [ ! -f "$DEPLOY_DIR/.env" ]; then
    log "Creating .env (edit if defaults are wrong)"
    cat > "$DEPLOY_DIR/.env" <<EOF
CRYPTOPAN_CIPHERTEXT_DIR=$CRYPTOPAN_CIPHERTEXT_DIR
CRYPTOPAN_PLAINTEXT_DIR=$CRYPTOPAN_PLAINTEXT_DIR
CRYPTOPAN_KEY_FILE=./secrets/master.key
TZ=$(timedatectl show -p Timezone --value 2>/dev/null || echo UTC)
EOF
    log "  .env contents:"
    sed 's/^/    /' "$DEPLOY_DIR/.env"
fi

# -------- 6. Pull image --------
log "Pulling image $IMAGE"
cd "$DEPLOY_DIR"
docker compose pull

# -------- 7. systemd unit --------
SERVICE_FILE="/etc/systemd/system/cryptopan.service"
if [ ! -f "$SERVICE_FILE" ]; then
    log "Installing systemd unit $SERVICE_FILE"
    sudo cp "$REPO_ROOT/deploy/systemd/cryptopan.service" "$SERVICE_FILE"
    sudo systemctl daemon-reload
    sudo systemctl enable cryptopan.service
fi

# -------- 8. Start --------
log "Starting cryptopan"
cd "$DEPLOY_DIR"
docker compose up -d

# -------- 9. Verify --------
sleep 3
if docker compose ps | grep -q "running\|healthy"; then
    log ""
    log "✅ cryptoPan deployed successfully"
    log ""
    log "Useful commands:"
    log "  systemctl status cryptopan   # service status"
    log "  journalctl -u cryptopan -f   # logs (systemd)"
    log "  cd $DEPLOY_DIR && docker compose logs -f   # logs (container)"
    log "  cd $DEPLOY_DIR && docker compose restart  # restart"
    log ""
    log "Mount point: $CRYPTOPAN_PLAINTEXT_DIR"
    log "Ciphertext:  $CRYPTOPAN_CIPHERTEXT_DIR"
    log "Master key:  $KEY_FILE"
else
    log "❌ Container did not start. Checking logs..."
    docker compose logs --tail 30
    exit 1
fi