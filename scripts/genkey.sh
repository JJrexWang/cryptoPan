#!/usr/bin/env bash
#
# Generate a cryptopan master key.
#
# Output: 32-character hex string (16 bytes / 128-bit) on stdout.
# Usage:
#   bash scripts/genkey.sh                    # print to stdout
#   bash scripts/genkey.sh > secrets/master.key  # save to file
#   bash scripts/genkey.sh 32                 # 32-byte / 256-bit key
#
# IMPORTANT: Back up this key! Loss = data loss.
# cryptopan does NOT store the key anywhere except the file you point at.
set -euo pipefail

BYTES="${1:-16}"
if (( BYTES < 8 || BYTES > 64 )); then
    echo "ERROR: byte count must be 8-64 (got $BYTES)" >&2
    exit 1
fi

head -c "$BYTES" /dev/urandom | xxd -p -c 256
echo "" >&2  # newline for nicer display in scripts

echo "⚠️  Back up this key! Loss = total data loss." >&2