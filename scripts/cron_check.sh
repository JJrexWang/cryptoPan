#!/usr/bin/env bash
# Hourly cron job for cryptoPan.
# Verifies: binary still builds, tests pass, mount is healthy.
# If anything is broken, write to logs/cron-alerts.log so the agent
# can pick it up on next heartbeat.
set -uo pipefail

PROJECT_DIR="/home/jjrex/.openclaw/workspace/cryptoPan"
LOG_DIR="$PROJECT_DIR/logs"
ALERT_LOG="$LOG_DIR/cron-alerts.log"
HEALTH_LOG="$LOG_DIR/cron-health.log"
mkdir -p "$LOG_DIR"

TS() { date "+%Y-%m-%dT%H:%M:%S%z"; }
log_health() { echo "$(TS) [HEALTH] $*" >> "$HEALTH_LOG"; }
log_alert()  { echo "$(TS) [ALERT]  $*" >> "$ALERT_LOG"; }

export PATH="$PATH:/home/jjrex/go/bin"

# 1. Build
cd "$PROJECT_DIR" || { log_alert "cd failed"; exit 1; }
if go build -o ./cryptopan ./cmd/cryptopan 2>> "$HEALTH_LOG"; then
    log_health "build ok"
else
    log_alert "build FAILED"
    exit 1
fi

# 2. Unit tests
if go test ./... >> "$HEALTH_LOG" 2>&1; then
    log_health "tests ok"
else
    log_alert "tests FAILED"
fi

# 3. E2E test (independent, in tmp dir)
if bash scripts/e2e_test.sh >> "$HEALTH_LOG" 2>&1; then
    log_health "e2e ok"
else
    log_alert "e2e FAILED"
fi

# 4. Clean up orphan test mounts.
# When the e2e test is killed (SIGKILL by the agent harness, OOM, or a
# system reboot mid-run) its `trap cleanup EXIT` never fires and the
# cryptopan FUSE process leaks. The user's PID 1 (systemd --user)
# reparents the orphan, so it survives forever and pollutes every
# subsequent `mount | grep cryptopan`. We only touch mounts under
# /tmp/tmp.*/mount (the e2e test's mktemp pattern) AND only after
# the process has been alive > 5 min — long enough that the e2e
# test's normal 10 s runtime is well within the safe window.
cleanup_orphan_mounts() {
    local mp pid etime tmp_id
    while IFS= read -r mp; do
        [[ -z "$mp" ]] && continue
        tmp_id=$(echo "$mp" | sed -n 's|^/tmp/tmp\.\([^/]*\)/mount$|\1|p')
        [[ -z "$tmp_id" ]] && continue
        # Find the cryptopan process holding this mount. Its cmdline
        # is "<bin> mount <cfg>" where <cfg> lives in the same tmp dir.
        pid=$(pgrep -f "cryptopan mount .*${tmp_id}/cfg/" 2>/dev/null | head -1 || true)
        [[ -z "$pid" ]] && {
            # No live process for this mount — try a direct unmount
            # in case the FUSE channel is just wedged.
            fusermount3 -u "$mp" 2>/dev/null || fusermount -u "$mp" 2>/dev/null || true
            log_health "unmounted orphan mount (no process): $mp"
            continue
        }
        etime=$(ps -o etimes= -p "$pid" 2>/dev/null | tr -d ' \n' || echo 0)
        etime="${etime:-0}"
        if [[ "$etime" -gt 300 ]]; then
            log_health "killing orphan cryptopan pid=$pid mount=$mp (alive ${etime}s)"
            kill "$pid" 2>/dev/null || true
            sleep 0.3
            kill -9 "$pid" 2>/dev/null || true
            sleep 0.2
            fusermount3 -u "$mp" 2>/dev/null || fusermount -u "$mp" 2>/dev/null || true
        else
            log_health "leaving live test mount alone: $mp (pid=$pid, ${etime}s old)"
        fi
    done < <(mount | awk '/cryptopan on \/tmp\/tmp\./ {print $3}')
}
cleanup_orphan_mounts

# 5. Is there a FUSE mount currently? List it.
if mount | grep -q cryptopan; then
    log_health "active mounts: $(mount | grep cryptopan | awk '{print $3}')"
else
    log_health "no active cryptopan mounts"
fi

# 6. Trim logs to last 200 lines
for f in "$HEALTH_LOG" "$ALERT_LOG"; do
    if [[ -f "$f" ]] && [[ $(wc -l < "$f") -gt 200 ]]; then
        tail -200 "$f" > "$f.tmp" && mv "$f.tmp" "$f"
    fi
done

# 7. Show last 5 lines of health for visibility
echo "--- $(TS) health summary ---"
tail -5 "$HEALTH_LOG"
echo "--- alerts (if any) ---"
tail -5 "$ALERT_LOG" 2>/dev/null || echo "(none)"
