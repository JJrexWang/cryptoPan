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

# Master key must not be world-readable inside the container
chmod 600 /run/secrets/master.key 2>/dev/null || true

# ---- Run ----
# We exec into cryptopan with whatever args docker-compose.yml / CMD passed.
# Default CMD is: sync --config /etc/cryptopan/cryptopan.yaml
exec cryptopan "$@"