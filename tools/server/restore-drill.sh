#!/bin/bash
# Badger restore drill: once a week (badger-restore-drill.timer) a machine
# proves that last night's backup can be restored. A backup nobody has
# restored is a hope, not a backup.
#
# It never touches live data. It:
#   1. takes the newest night in backup/out (it must be under 26 hours old),
#   2. decrypts and unpacks it into a temporary folder, with its pictures
#      (restore.sh all --extract: the same code a real restore runs),
#   3. loads every tool's store from that folder (badger-scan --check-data),
#   4. does the same check on the live data and compares the file counts per
#      tool: the backup may be a day's work behind, not more,
#   5. removes the folder and writes one line to backup/state/drill.json.
#
# Fine: it stays quiet. Not fine: it alerts the way watchdog.sh does (a line
# in backup/state/incidents.log and a mail through the backup web app).
#
#   restore-drill.sh          the drill (the timer runs this)
#   restore-drill.sh --dry    the same, without the mail
#
# DRILL_SLACK (25) and DRILL_SLACK_PCT (20): how many files a tool's backup
# may be behind live, whichever is more.
set -uo pipefail
umask 077
export LC_ALL=C
FS=${BADGER_FS:-} # another root folder, for the tests
D=$FS/opt/badger-scan
B=$D/backup
LOG=${WATCHDOG_LOG:-$B/state/incidents.log}
STATE=$B/state/drill.json
BIN=${BADGER_BIN:-$D/badger-scan}
SLACK=${DRILL_SLACK:-25}
SLACK_PCT=${DRILL_SLACK_PCT:-20}
dry=0
[ "${1:-}" = "--dry" ] && dry=1
# shellcheck disable=SC1091
. "$B/conf" 2> /dev/null || true
mkdir -p "$B/state"
W=$(mktemp -d /tmp/badger-drill.XXXXXX)
trap 'rm -rf "${W:?}"' EXIT

say() { echo "$(date -u +%FT%TZ) $*" | tee -a "$LOG"; }
alert() { # the same as watchdog.sh's
    say "ALERT: $*"
    [ "$dry" = 1 ] && return
    if [ -n "${URL:-}" ] && [ -n "${TOKEN:-}" ]; then
        curl -sS -L --max-time 60 -G "$URL" --data-urlencode "token=$TOKEN" --data-urlencode "alert=$*" -o /dev/null || true
    fi
}
result() { # result <true|false> <note>: the one line, also printed
    local note
    note=$(printf '%s' "$2" | tr -d '"\\' | tr '\n' ' ')
    printf '{"at":"%s","ok":%s,"note":"%s"}\n' "$(date -u +%FT%TZ)" "$1" "$note" | tee "$STATE.tmp"
    mv "$STATE.tmp" "$STATE"
}
fail() {
    result false "$1"
    alert "restore drill failed: $1"
    exit 1
}
# check <data folder> <output file>: the program's own check, with no settings
check() {
    env -i PATH="$PATH" "$BIN" --check-data "$1" > "$2" 2>&1
}
# files_of <output file>: "tool count" per line
files_of() { sed -n 's/^check-data \([a-z]*\): files=\([0-9]*\) .*/\1 \2/p' "$1"; }

# 1. The newest night.
newest=$(find "$B/out" -maxdepth 1 -type f -name 'badger-data-*.tgz.gpg' 2> /dev/null | sort -r | head -1)
[ -n "$newest" ] || fail "there is no backup in backup/out"
name=$(basename "$newest")
if [ -n "$(find "$newest" -mmin +1560)" ]; then
    fail "the newest backup ($name) is more than 26 hours old: the nightly backup is not running"
fi

# 2. Unpack it, away from the live data.
if ! "$B/restore.sh" all --extract "$W/x" "$newest" > "$W/restore.log" 2>&1; then
    fail "$name does not unpack: $(grep -v '^Backup:' "$W/restore.log" | tail -2 | tr '\n' ' ')"
fi

# 3. Would every tool start on it?
[ -x "$BIN" ] || fail "the program is not at its place, so the backup cannot be checked"
rc=0
check "$W/x/opt/badger-scan/data" "$W/restored.txt" || rc=$?
if ! grep -q '^check-data ' "$W/restored.txt"; then
    fail "the installed program does not know --check-data yet (it is older than the drill): deploy first"
fi
if [ "$rc" != 0 ]; then
    fail "$name unpacks but its data does not load: $(grep -E 'FAILED|does not load|unreadable' "$W/restored.txt" | head -4 | tr '\n' ' ')"
fi

# 4. Against live.
rc=0
check "$D/data" "$W/live.txt" || rc=$?
if [ "$rc" != 0 ]; then
    fail "$name is fine, but the LIVE data does not pass the same check: $(grep -E 'FAILED|does not load|unreadable' "$W/live.txt" | head -4 | tr '\n' ' ')"
fi
files_of "$W/restored.txt" > "$W/r"
short=""
summary=""
while read -r tool live; do
    got=$(awk -v t="$tool" '$1 == t { print $2 }' "$W/r")
    got=${got:-0}
    allow=$((live * SLACK_PCT / 100))
    [ "$allow" -ge "$SLACK" ] || allow=$SLACK
    summary="$summary $tool $got/$live"
    if [ "$got" -lt $((live - allow)) ] || { [ "$live" -gt 0 ] && [ "$got" -eq 0 ]; }; then
        short="$short $tool has $got files in the backup and $live live;"
    fi
done < <(files_of "$W/live.txt")
[ -z "$short" ] || fail "$name loads, but it holds far fewer files than live:$short"

# 5. Fine.
result true "$name unpacks and every tool loads from it; files in backup/live:$summary"
