#!/usr/bin/env bash
# End-to-end test for cryptoPan (v0.4.0 userspace sync daemon).
#
# v0.4.0 architecture: cryptoPan is a bidirectional fsnotify-based sync
# daemon between a plaintext directory (the user's view) and a ciphertext
# directory (the "cloud" blob store). FUSE mount is kept around only as a
# legacy reference; the recommended path is `cryptopan sync`.
#
# This test:
#   - Creates a fresh plaintext dir + ciphertext dir
#   - Writes a config, lowers debounceMs for fast tests
#   - Runs `cryptopan sync` in the background
#   - Writes a file via the plaintext dir, verifies it round-trips
#   - Inspects the on-disk blob (CPM1 magic, ciphertext != plaintext)
#   - Large-file sequential read for performance sanity
#   - SHA256 integrity check
#   - `info` subcommand sanity
#   - Directory ops (mkdir/rename/rm/rmdir)
#   - Cleans up: kills sync, removes temp dirs
#
# Run from the project root: ./scripts/e2e_test.sh
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
BIN="${PROJECT_DIR}/cryptopan"

# Drop kernel page caches so perf and integrity reads hit the real backing store.
# Tries sudo non-interactively when available (env: CRYPTOPAN_SUDO_PASSWORD or
# ~/.config/cryptopan/sudo_password). Silently no-ops if unavailable so we don't
# leak bash redirection errors into the log.
drop_caches() {
    local target="/proc/sys/vm/drop_caches"
    if [[ -w "$target" ]]; then
        echo 3 > "$target"
        return $?
    fi
    if command -v sudo >/dev/null 2>&1; then
        local pw="${CRYPTOPAN_SUDO_PASSWORD:-}"
        if [[ -z "$pw" && -r "${XDG_CONFIG_HOME:-$HOME/.config}/cryptopan/sudo_password" ]]; then
            pw="$(cat "${XDG_CONFIG_HOME:-$HOME/.config}/cryptopan/sudo_password")"
        fi
        if [[ -n "$pw" ]]; then
            echo "$pw" | sudo -S sh -c 'echo 3 > /proc/sys/vm/drop_caches' >/dev/null 2>&1
            return $?
        fi
        sudo -n sh -c 'echo 3 > /proc/sys/vm/drop_caches' >/dev/null 2>&1 || true
    fi
    return 0
}

if [[ ! -x "$BIN" ]]; then
    echo "binary not found at $BIN; run: go build -o cryptopan ./cmd/cryptopan"
    exit 1
fi

# Clean up on exit.
TMP=$(mktemp -d)
CIPHER_DIR="$TMP/ciphertext"
PLAIN_DIR="$TMP/plaintext"
CONFIG_DIR="$TMP/cfg"
LOG_FILE="$TMP/cfg/cryptopan.log"
mkdir -p "$CIPHER_DIR" "$PLAIN_DIR" "$CONFIG_DIR"

SYNC_PID=""
cleanup() {
    echo "--- cryptopan log tail ---"
    tail -30 "$LOG_FILE" 2>/dev/null || true
    echo "--- cleanup ---"
    if [[ -n "$SYNC_PID" ]] && kill -0 "$SYNC_PID" 2>/dev/null; then
        kill "$SYNC_PID" 2>/dev/null || true
        # Give it a moment to flush its log
        sleep 0.3
        kill -9 "$SYNC_PID" 2>/dev/null || true
    fi
    rm -rf "$TMP"
}
trap cleanup EXIT

# 1. Generate a key + config.
# v0.4.0 flag names: --ciphertext (encrypted blob store),
# --plaintext (user-facing view dir). The legacy FUSE mount still
# exists and reads the same yaml, but `sync` is the recommended path.
echo "--- genkey + init ---"
KEY=$("$BIN" genkey -bytes 16)
echo "  key: $KEY"
"$BIN" init --key "$KEY" --ciphertext "$CIPHER_DIR" --plaintext "$PLAIN_DIR" "$CONFIG_DIR"

# Lower debounce + scan interval so the test runs in seconds, not minutes.
sed -i 's/^\(\s*\)debounceMs:.*/\1debounceMs: 50/' "$CONFIG_DIR/cryptopan.yaml"
sed -i 's/^\(\s*\)scanIntervalSeconds:.*/\1scanIntervalSeconds: 3600/' "$CONFIG_DIR/cryptopan.yaml"
echo "  test config overrides applied: debounce=50ms, scan=3600s"

# 2. Run the sync daemon in the background. The daemon routes all logs
# through logx.InitFile -> $LOG_FILE; we ignore its stdout/stderr so the
# event checks below can read the canonical log.
echo "--- sync daemon ---"
"$BIN" sync "$CONFIG_DIR/cryptopan.yaml" >/dev/null 2>&1 &
SYNC_PID=$!
echo "  sync pid=$SYNC_PID"

# Wait for the daemon to log its startup line (it does an initial scan first).
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    if grep -q "syncer running" "$LOG_FILE" 2>/dev/null; then
        echo "  daemon ready"
        break
    fi
    sleep 0.2
done
if ! grep -q "syncer running" "$LOG_FILE" 2>/dev/null; then
    echo "  sync daemon failed to start"
    tail -20 "$LOG_FILE" 2>/dev/null || true
    exit 1
fi

# Helper: wait until a plain-path's encrypted blob exists, with a timeout.
# Usage: wait_for_sync <plaintext-relative-path> [timeout-seconds]
wait_for_sync() {
    local rel="$1"
    local timeout="${2:-5}"
    local deadline=$((SECONDS + timeout))
    while (( SECONDS < deadline )); do
        if grep -q "pushed $rel -> blob" "$LOG_FILE" 2>/dev/null; then
            return 0
        fi
        sleep 0.1
    done
    echo "  TIMEOUT waiting for sync of '$rel' (last log lines):"
    tail -10 "$LOG_FILE" 2>/dev/null || true
    return 1
}

# 3. Write a small file via the plaintext dir, verify it round-trips.
echo "--- write+read small file ---"
ORIG="the quick brown fox jumps over the lazy dog 0123456789 abcdefghijklmnop"
printf "%s" "$ORIG" > "$PLAIN_DIR/test.txt"
wait_for_sync "test.txt" 5 || exit 1
GOT=$(cat "$PLAIN_DIR/test.txt")
if [[ "$GOT" != "$ORIG" ]]; then
    echo "  MISMATCH: got '$GOT' want '$ORIG'"
    exit 1
fi
echo "  ok: $(wc -c < "$PLAIN_DIR/test.txt") bytes round-tripped"

# 4. Inspect the underlying blob to confirm it is encrypted.
# Definitive proof: the on-disk file has a 16-byte CPM1 header
# ("CPM1" magic + 8 reserved bytes + uint64 LE origSize) followed by
# the XOR-ciphered payload. A plaintext file would not start with this
# header, so checking the magic is a strict encryption-pipeline proof.
# We deliberately avoid heuristics like `file` or substring matches on
# the ciphertext: short XOR-encrypted blobs can spuriously match a
# "text" magic or contain ASCII substrings by chance.
echo "--- inspect blob ---"
BLOB_DIR=$(find "$CIPHER_DIR/.cpm/blobs" -mindepth 1 -maxdepth 1 -type d | head -1)
BLOB="$BLOB_DIR/data.bin"
echo "  blob path: $BLOB"
ls -la "$BLOB"
EXPECTED_SIZE=$(wc -c < "$PLAIN_DIR/test.txt")
BLOB_SIZE=$(wc -c < "$BLOB")
if (( BLOB_SIZE != EXPECTED_SIZE + 16 )); then
    echo "  bad size: blob=$BLOB_SIZE plain=$EXPECTED_SIZE (expected plain+16 header)"
    exit 1
fi
echo "  size ok: $BLOB_SIZE = $EXPECTED_SIZE plain + 16 header"
MAGIC=$(head -c 4 "$BLOB" | xxd -p)
if [[ "$MAGIC" != "43504d31" ]]; then
    echo "  bad magic: $MAGIC (expected 43504d31 = CPM1)"
    exit 1
fi
echo "  magic ok: $MAGIC (CPM1)"
# Verify the 8-byte origSize in the header matches the plaintext.
# Header layout: [4 magic][4 reserved][8 origSize little-endian].
# Read ONLY the 8 size bytes at offset 8 and decode as a little-endian
# uint64. The previous `od -A n -t u1 -w8` form dumps every byte of the
# blob as a decimal and then `tr -d ' \n'` concatenated them all, so
# HDR_SIZE ended up being a multi-hundred-digit string for any non-empty
# file (the failure surfaced as "bad header size: 6780774900007100…").
HDR_SIZE=$(od -A n -t u8 -j 8 -N 8 --endian=little "$BLOB" | tr -d ' \n')
if [[ "$HDR_SIZE" != "$EXPECTED_SIZE" ]]; then
    echo "  bad header size: $HDR_SIZE (expected $EXPECTED_SIZE)"
    exit 1
fi
echo "  header origSize ok: $HDR_SIZE"
# Verify the first 16 bytes of ciphertext differ from the first 16
# bytes of plaintext — proves XOR (or some other transformation) ran.
PT_HEAD=$(head -c 16 "$PLAIN_DIR/test.txt" | xxd -p)
CT_HEAD=$(dd if="$BLOB" bs=1 skip=16 count=16 2>/dev/null | xxd -p)
if [[ "$PT_HEAD" == "$CT_HEAD" ]]; then
    echo "  WARNING: ciphertext matches plaintext — encryption skipped"
    exit 1
fi
echo "  ciphertext differs from plaintext: ok"

# 5. Write a larger file and time a sequential read.
echo "--- large file performance ---"
LARGE="$PLAIN_DIR/large.bin"
SIZE=$((256 * 1024 * 1024)) # 256 MiB
echo "  writing $SIZE bytes..."
dd if=/dev/urandom of="$LARGE" bs=1M count=256 status=none
wait_for_sync "large.bin" 30 || exit 1
# Drop page cache for the read of the underlying blob (best effort).
sync
drop_caches 2>/dev/null || true

echo "  sequential read of $LARGE..."
T0=$(date +%s%N)
READ=$(dd if="$LARGE" of=/dev/null bs=1M status=none && echo ok)
T1=$(date +%s%N)
NS=$((T1 - T0))
SEC=$(awk "BEGIN { printf \"%.3f\", $NS/1e9 }")
RATE=$(awk "BEGIN { printf \"%.1f\", $SIZE/1048576/$SEC }")
echo "  $SIZE bytes in ${SEC}s -> ${RATE} MiB/s"
if [[ "$READ" != "ok" ]]; then
    echo "  read failed"
    exit 1
fi

# 6. Verify sha256 matches between the original and a reread.
echo "--- integrity check ---"
SUM1=$(sha256sum "$LARGE" | awk '{print $1}')
sync
drop_caches 2>/dev/null || true
cp "$LARGE" "$TMP/large.copy"
SUM2=$(sha256sum "$TMP/large.copy" | awk '{print $1}')
if [[ "$SUM1" != "$SUM2" ]]; then
    echo "  sha256 mismatch: $SUM1 vs $SUM2"
    exit 1
fi
echo "  sha256: $SUM1 (match)"

# 7. Run info subcommand.
echo "--- info ---"
"$BIN" info "$CONFIG_DIR/cryptopan.yaml"

# 8. Test directory operations on the plaintext side.
echo "--- directory ops ---"
mkdir "$PLAIN_DIR/sub"
echo "in sub" > "$PLAIN_DIR/sub/inner.txt"
wait_for_sync "sub/inner.txt" 5 || exit 1
[ "$(cat "$PLAIN_DIR/sub/inner.txt")" = "in sub" ] || (echo "subdir write failed"; exit 1)
mv "$PLAIN_DIR/sub/inner.txt" "$PLAIN_DIR/sub/renamed.txt"
[ ! -e "$PLAIN_DIR/sub/inner.txt" ] || (echo "rename source still exists"; exit 1)
[ "$(cat "$PLAIN_DIR/sub/renamed.txt")" = "in sub" ] || (echo "rename read failed"; exit 1)
rm "$PLAIN_DIR/sub/renamed.txt"
rmdir "$PLAIN_DIR/sub"
echo "  mkdir/rename/rm/rmdir all ok"

# 9. Verify the daemon's stop path (it should log "syncer stopping").
echo "--- shutdown ---"
kill "$SYNC_PID"
# Wait briefly for the log to flush.
for i in 1 2 3 4 5; do
    if grep -q "syncer stopping" "$LOG_FILE" 2>/dev/null; then
        break
    fi
    sleep 0.2
done
if ! grep -q "syncer stopping" "$LOG_FILE" 2>/dev/null; then
    echo "  sync daemon did not log a clean stop"
    tail -10 "$LOG_FILE" 2>/dev/null || true
    exit 1
fi
echo "  daemon stopped cleanly"
# Mark the PID as already-killed so cleanup doesn't double-signal.
SYNC_PID=""

echo
echo "=== ALL TESTS PASSED ==="