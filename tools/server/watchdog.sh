#!/bin/bash
# Badger watchdog: every 5 minutes (badger-watchdog.timer).
#
# Two separate things:
#   1. Is Badger answering (/healthz)? Not answering is never read as "the
#      data is bad": it is restarted once after 15 minutes and an alert goes
#      out when it stays down. No data is touched.
#   2. Is an app's data gone, emptied or corrupt (a .json that does not
#      parse)? Then that one app is restored from the newest healthy nightly
#      backup (restore.sh), and an alert goes out.
#
# Guards, so a passing hiccup never rolls data back:
#   - a data problem must be seen on two checks in a row (5 minutes apart)
#   - each app is restored automatically at most once in 24 hours; after that
#     it only alerts
#   - restore.sh keeps a safety copy of the current data first, and does
#     nothing without one
#   - if the newest copy is no better, the previous nights are tried (up to 3)
#
#   watchdog.sh          the check (the timer runs this)
#   watchdog.sh --dry    say what it would do, change nothing
#
# Alerts are mailed by the web app that also receives the backups; its
# address and token are in the conf file next to this script (URL=, TOKEN=).
set -uo pipefail
FS=${BADGER_FS:-} # another root folder, for the tests
B=$FS/opt/badger-scan/backup
D=${BADGER_DATA:-$FS/opt/badger-scan/data} # overridable for a rehearsal
W=${WATCHDOG_STATE:-$B/state/watchdog}
mkdir -p "$W"
LOG=${WATCHDOG_LOG:-$B/state/incidents.log}
dry=0
[ "${1:-}" = "--dry" ] && dry=1
# shellcheck disable=SC1091
. "$B/conf" 2> /dev/null || true

APPS="snore snort snap snitch snoop sniff snug scanner"
parts() {
    case $1 in
        snore | snort | snap | snitch | snoop) echo "$1" ;;
        snug) echo checkins ;;
        sniff) echo "sniff_events.json sniff_link_key sniff_secret_aliases.json sniff_secrets.json sniff_sessions.json" ;;
        scanner) echo "events faces sponsors.json secret" ;;
    esac
}

say() { echo "$(date -u +%FT%TZ) $*" | tee -a "$LOG"; }
alert() { # mail through the backup web app, once it is connected
    say "ALERT: $*"
    [ "$dry" = 1 ] && return
    if [ -n "${URL:-}" ] && [ -n "${TOKEN:-}" ]; then
        curl -sS -L --max-time 60 -G "$URL" --data-urlencode "token=$TOKEN" --data-urlencode "alert=$*" -o /dev/null || true
    fi
}

# problems <app>: prints what is wrong with the app's data, nothing when fine.
problems() {
    local app=$1 p n last
    for p in $(parts "$app"); do
        if [ ! -e "$D/$p" ]; then
            echo "$p is gone"
            continue
        fi
        if [ -d "$D/$p" ]; then
            n=$(find "$D/$p" -type f | wc -l)
            last=$(cat "$W/count-$app-${p//\//_}" 2> /dev/null || echo 0)
            if [ "$n" -eq 0 ] && [ "$last" -gt 0 ]; then echo "$p is empty (had $last files)"; fi
        fi
    done
    # shellcheck disable=SC2046
    python3 - "$D" $(parts "$app") << 'EOF'
import json, os, sys
root = sys.argv[1]
for part in sys.argv[2:]:
    p = os.path.join(root, part)
    files = [p] if os.path.isfile(p) else [os.path.join(r, f) for r, _, fs in os.walk(p) for f in fs]
    for f in files:
        if f.endswith(".json"):
            try:
                with open(f) as fh:
                    json.load(fh)
            except Exception:
                print(os.path.relpath(f, root) + " is corrupt")
EOF
}

remember_counts() { # the file counts of a healthy app, to notice when it empties
    local app=$1 p
    for p in $(parts "$app"); do
        [ -d "$D/$p" ] && find "$D/$p" -type f | wc -l > "$W/count-$app-${p//\//_}"
    done
}

recent_restore() { # restored automatically in the last 24 hours?
    local f=$W/restored-$1
    [ -f "$f" ] && [ -z "$(find "$f" -mmin +1440)" ]
}

restore_app() { # restore_app <app> <why>: newest healthy copy, up to 3 nights back
    local app=$1 why=$2 file
    if recent_restore "$app"; then
        alert "$app: $why. Already restored automatically in the last 24 hours, so not again: needs a look."
        return
    fi
    if [ "$dry" = 1 ]; then
        say "DRY: would restore $app ($why)"
        return
    fi
    touch "$W/restored-$app"
    for file in $(find "$B/out" -maxdepth 1 -name 'badger-data-*.tgz.gpg' 2> /dev/null | sort -r | head -3); do
        say "$app: $why. Restoring from $(basename "$file")"
        if "$B/restore.sh" "$app" "$file" >> "$LOG" 2>&1 && [ -z "$(problems "$app")" ]; then
            remember_counts "$app"
            alert "$app: $why. Restored automatically from $(basename "$file"); Badger is up. The data before the restore is in $B/before-restore/."
            return
        fi
    done
    alert "$app: $why. Automatic restore did not fix it (tried the last 3 nights): needs a look."
}

# 1. Is Badger up? A restart, then an alert. Never a restore.
code=$(curl -s -o /dev/null --max-time 10 -w '%{http_code}' http://127.0.0.1:8081/healthz || true)
if [ "$code" = "000" ] || [ "${code:0:1}" = "5" ]; then
    down=$(($(cat "$W/down" 2> /dev/null || echo 0) + 1))
    echo "$down" > "$W/down"
    say "Badger not answering (HTTP $code), check $down"
    if [ "$down" -eq 3 ]; then # 15 minutes: longer than any deploy
        [ "$dry" = 1 ] || systemctl restart badger-scan
        say "restarted badger-scan"
    elif [ "$down" -eq 5 ]; then # still down 10 minutes after the restart
        # Down is not lost data: no restore here (it would put last night's
        # copy over today's scans). Alert only; section 2 below still restores
        # an app whose data is really gone or corrupt once Badger answers.
        alert "Badger stayed down 10 minutes after a restart: needs a look. No data was touched."
    elif [ "$down" -gt 5 ] && [ $((down % 12)) -eq 0 ]; then
        alert "Badger has been down for $((down * 5)) minutes"
    fi
    exit 0
fi
[ -f "$W/down" ] && {
    say "Badger answering again (HTTP $code)"
    rm -f "$W/down"
}

# 2. Each app's data: gone, emptied or corrupt, two checks in a row.
for app in $APPS; do
    p=$(problems "$app")
    if [ -z "$p" ]; then
        rm -f "$W/strike-$app"
        remember_counts "$app"
        continue
    fi
    why=$(echo "$p" | head -3 | paste -sd';' -)
    if [ -f "$W/strike-$app" ]; then
        rm -f "$W/strike-$app"
        restore_app "$app" "$why"
    else
        say "$app: $why (checking again in 5 minutes)"
        [ "$dry" = 1 ] || touch "$W/strike-$app"
    fi
done
