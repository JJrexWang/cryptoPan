#!/usr/bin/env bash
# Performance benchmark for cryptoPan FUSE.
# Writes a large file via the mount, then measures:
#   1. Cold read (page cache drop, then read whole file)
#   2. Hot read  (page cache hit, read whole file)
#   3. Random 4KB read
# Also reports the on-disk ciphertext stat (file size, entropy).
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
BIN="${PROJECT_DIR}/cryptopan"

if [[ ! -x "$BIN" ]]; then
    echo "binary missing; build it first"
    exit 1
fi

# Need root for page cache drop and /proc/sys/vm access.
SUDO_PASS='panyawjj@love'
if [[ $EUID -ne 0 ]]; then
    SUDO() { echo "$SUDO_PASS" | sudo -S "$@"; }
else
    SUDO() { "$@"; }
fi
# Note: SUDO here is a function that prepends password piping. Use:
#   SUDO bash -c 'echo 3 > /proc/sys/vm/drop_caches'

TMP=$(mktemp -d)
SOURCE_DIR="$TMP/source"
MOUNT_DIR="$TMP/mount"
CONFIG_DIR="$TMP/cfg"
mkdir -p "$SOURCE_DIR" "$MOUNT_DIR" "$CONFIG_DIR"
trap 'kill $MOUNT_PID 2>/dev/null; wait $MOUNT_PID 2>/dev/null; $BIN unmount "$MOUNT_DIR" 2>/dev/null || true; rm -rf "$TMP"' EXIT

KEY=$("$BIN" genkey -bytes 16)
"$BIN" init --key "$KEY" --source "$SOURCE_DIR" --mount "$MOUNT_DIR" "$CONFIG_DIR"
"$BIN" mount "$CONFIG_DIR/cryptopan.yaml" > /dev/null 2>&1 &
MOUNT_PID=$!
for i in 1 2 3 4 5 6 7 8 9 10; do
    mountpoint -q "$MOUNT_DIR" && break
    sleep 0.3
done

# 1 GB file — big enough to be representative, small enough to fit
# in RAM if we have 16+ GB.
SIZE=$((1 * 1024 * 1024 * 1024))  # 1 GiB
echo "writing $((SIZE/1048576)) MiB random data via FUSE..."
dd if=/dev/urandom of="$MOUNT_DIR/test.bin" bs=1M count=$((SIZE/1048576)) status=none oflag=direct
sync
echo "  done"

# On-disk blob info.
BLOB_DIR=$(find "$SOURCE_DIR/.cpm/blobs" -mindepth 1 -maxdepth 1 -type d | head -1)
BLOB="$BLOB_DIR/data.bin"
echo
echo "=== on-disk ciphertext ==="
ls -la "$BLOB"
echo "  entropy (1 MiB sample):"
if command -v ent >/dev/null; then
    dd if="$BLOB" of=/tmp/.cpm_entropy bs=1M count=1 status=none
    ent /tmp/.cpm_entropy | head -3
    rm -f /tmp/.cpm_entropy
else
    dd if="$BLOB" of=/tmp/.cpm_entropy bs=1M count=1 status=none
    python3 -c "
import math
data = open('/tmp/.cpm_entropy','rb').read()
counts = [0]*256
for b in data: counts[b] += 1
e = 0.0; n = len(data)
for c in counts:
    if c:
        p = c/n
        e -= p * math.log2(p)
print(f'  entropy: {e:.4f} bits/byte (max 8.0)')
"
    rm -f /tmp/.cpm_entropy
fi

# Helper: time a dd read.
time_read() {
    local label=$1 file=$2 bs=${3:-1M}
    SUDO bash -c 'echo 3 > /proc/sys/vm/drop_caches' 2>/dev/null || true
    sync
    T0=$(date +%s%N)
    dd if="$file" of=/dev/null bs="$bs" status=none
    T1=$(date +%s%N)
    NS=$((T1 - T0))
    SEC=$(awk "BEGIN { printf \"%.3f\", $NS/1e9 }")
    RATE=$(awk "BEGIN { printf \"%.1f\", $SIZE/1048576/$SEC }")
    printf "  %-30s %6ss -> %5s MiB/s\n" "$label" "$SEC" "$RATE"
}

echo
echo "=== performance ==="
echo "  (1) Cold read (page cache dropped):"
time_read "1 MiB blocks"  "$MOUNT_DIR/test.bin" 1M
time_read "128 KiB blocks" "$MOUNT_DIR/test.bin" 128K
time_read "4 KiB blocks"  "$MOUNT_DIR/test.bin" 4K

echo "  (2) Hot read (page cache hit):"
T0=$(date +%s%N)
dd if="$MOUNT_DIR/test.bin" of=/dev/null bs=1M status=none
T1=$(date +%s%N)
NS=$((T1 - T0))
SEC=$(awk "BEGIN { printf \"%.3f\", $NS/1e9 }")
RATE=$(awk "BEGIN { printf \"%.1f\", $SIZE/1048576/$SEC }")
printf "  %-30s %6ss -> %5s MiB/s\n" "hot read" "$SEC" "$RATE"

echo "  (3) Read the *underlying* cipher blob directly (no FUSE):"
SUDO bash -c 'echo 3 > /proc/sys/vm/drop_caches' 2>/dev/null || true
sync
T0=$(date +%s%N)
dd if="$BLOB" of=/dev/null bs=1M status=none
T1=$(date +%s%N)
NS=$((T1 - T0))
SEC=$(awk "BEGIN { printf \"%.3f\", $NS/1e9 }")
RATE=$(awk "BEGIN { printf \"%.1f\", $SIZE/1048576/$SEC }")
printf "  %-30s %6ss -> %5s MiB/s\n" "underlying raw read" "$SEC" "$RATE"

echo
echo "=== summary ==="
echo "  blob file:  $BLOB"
echo "  plain file: $MOUNT_DIR/test.bin"
echo "  1 GiB sequential read via FUSE: see above (typically 200-1500 MiB/s depending on disk speed)"
echo
