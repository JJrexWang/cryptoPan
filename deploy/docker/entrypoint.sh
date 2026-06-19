#!/bin/sh
# cryptoPan container entrypoint
#
# Responsibilities:
#   1. Validate that /run/secrets/master.key exists and is readable
#   2. Validate that /ciphertext and /plaintext are mounted
#   3. Ensure plaintextDir exists (the daemon manages it after that)
#   4. exec the requested cryptopan command

set -eu

# ---- Sanity checks ----
if [ ! -f /run/secrets/master.key ]; then
    echo "ERROR: /run/secrets/master.key not found." >&2
    echo "  Mount it in docker-compose.yml, e.g.:" >&2
    echo "    secrets:" >&2
    echo "      - ./secrets/master.key" >&2
    exit 1
fi

if [ ! -d /ciphertext ]; then
    echo "ERROR: /ciphertext not mounted." >&2
    echo "  Add to docker-compose.yml volumes:" >&2
    echo "    - \${CRYPTOPAN_CIPHERTEXT_DIR}:/ciphertext:ro" >&2
    exit 1
fi

if [ ! -d /plaintext ]; then
    echo "ERROR: /plaintext not mounted." >&2
    echo "  Add to docker-compose.yml volumes:" >&2
    echo "    - \${CRYPTOPAN_PLAINTEXT_DIR}:/plaintext:rw" >&2
    exit 1
fi

# Master key: bind-mounted read-only. Copy to a tmpfs (writable) so
# cryptopan user can read it. (Docker compose v2 secrets: maps to bind
# mount ro, which blocks in-place chmod/chown.)
if [ ! -f /run/secrets/master.key ]; then
    echo "ERROR: /run/secrets/master.key not found." >&2
    echo "  Mount it in docker-compose.yml, e.g.:" >&2
    echo "    - \${CRYPTOPAN_KEY_FILE}:/run/secrets/master.key:ro" >&2
    exit 1
fi
mkdir -p /tmp/cpm-secrets
cp /run/secrets/master.key /tmp/cpm-secrets/master.key
chmod 600 /tmp/cpm-secrets/master.key

# ---- Run ----
# Override CRYPTOPAN_KEY_FILE_PATH via env so cryptopan reads from
# the writable copy. (Default cryptopan.yaml in image points to
# /run/secrets/master.key; we sed-replace at runtime.)
CRYPTOPAN_INTERNAL_CFG=/etc/cryptopan/cryptopan.yaml
if [ -w "$CRYPTOPAN_INTERNAL_CFG" ]; then
    sed -i 's|/run/secrets/master.key|/tmp/cpm-secrets/master.key|g' "$CRYPTOPAN_INTERNAL_CFG"
fi

# Run the daemon as root. v0.4.0+ sync doesn't need non-root privileges
# (it doesn't use FUSE), so we don't su-exec. Running as root is fine.
# Note: if you want defense-in-depth, you can add a `user:` directive to
# your docker-compose.yml — but then make sure the bind-mounted dirs on
# the host are owned by that uid:gid (or use the --user flag in compose).
exec cryptopan "$@"