#!/bin/bash
# Badger restore: put one app (or everything) back from the nightly backup.
#
#   sudo /opt/badger-scan/backup/restore.sh <app> [--check] [--partial] [YYYY-MM-DD | badger-data-....tgz.gpg]
#   sudo /opt/badger-scan/backup/restore.sh all --extract <new folder> [YYYY-MM-DD | badger-data-....tgz.gpg]
#
#   app: snore snort snap snitch snoop sniff snug scanner all
#   --check    show what would be restored, change nothing
#   --extract  unpack the whole backup into a new folder and stop: nothing
#              live is touched (the weekly drill and a move to a new machine
#              use this; the folder then holds opt/badger-scan/data, the
#              settings file and the configuration)
#   --partial  go on although some pictures of that night are in no archive
#              found here (they are counted and stay missing)
#   default    the newest night in /opt/badger-scan/backup/out; "all" on the
#              live data needs the night typed out
#
# A night is its badger-data file plus the pictures archives it needs: the
# newest badger-pictures-<date> at or before it and every
# badger-pictures-new-<date> from that one on (see backup.sh). They are
# looked for next to the badger-data file. Parts (<name>.part-00, ...) are
# joined here; nights from before the split are one file with everything in
# it and restore the same way.
#
# What it does: decrypts, checks every picture of that night against the
# night's own list, keeps a safety copy of what is there now
# (backup/before-restore/; no safety copy, no restore), stops the service,
# puts the app's data back, starts the service and checks it answers. Other
# apps are not touched.
set -euo pipefail
umask 077
export LC_ALL=C
FS=${BADGER_FS:-} # another root folder, for the tests
B=$FS/opt/badger-scan/backup
D=$FS/opt/badger-scan/data

usage() {
    sed -n '2,30p' "$0"
    exit 2
}
app=${1:-}
[ -n "$app" ] || usage
shift
check=0
partial=0
extract=""
pick=""
while [ $# -gt 0 ]; do
    case $1 in
        --check) check=1 ;;
        --partial) partial=1 ;;
        --extract)
            extract=${2:-}
            [ -n "$extract" ] || usage
            shift
            ;;
        -*) usage ;;
        *) pick=$1 ;;
    esac
    shift
done

case $app in
    snore | snort | snap | snitch | snoop) parts="$app" ;;
    snug) parts="checkins" ;;
    sniff) parts="sniff_events.json sniff_link_key sniff_secret_aliases.json sniff_secrets.json sniff_sessions.json" ;;
    scanner) parts="events faces sponsors.json secret" ;;
    all) parts="." ;;
    *) usage ;;
esac
if [ -n "$extract" ] && [ "$app" != all ]; then usage; fi
if [ "$app" = all ] && [ -z "$pick" ] && [ "$check" = 0 ] && [ -z "$extract" ]; then
    echo "Restoring everything puts every app back to that night. Say which night: restore.sh all YYYY-MM-DD"
    exit 2
fi

W=$(mktemp -d /tmp/badger-restore.XXXXXX)
trap 'rm -rf "${W:?}"' EXIT
mkdir "$W/joined" "$W/x" "$W/m"

# archives <folder> <name pattern>: the archives there, whole or in parts, newest first
archives() {
    find "$1" -maxdepth 1 -type f \( -name "$2" -o -name "$2.part-[0-9][0-9]" \) 2> /dev/null |
        sed 's|.*/||; s/\.part-[0-9][0-9]$//' | sort -ru
}
# whole <folder> <name>: the path of the archive, joined from its parts when needed
whole() {
    if [ -f "$1/$2" ]; then
        echo "$1/$2"
    elif [ -f "$1/$2.part-00" ]; then
        cat "$1/$2".part-[0-9][0-9] > "$W/joined/$2"
        echo "$W/joined/$2"
    fi
}
decrypt() { # decrypt <in> <out>
    gpg --batch --quiet --pinentry-mode loopback --passphrase-file "$B/pass" -d -o "$2" "$1"
}

# Which night.
if [ -n "$pick" ] && [ -f "$pick" ]; then
    O=$(cd "$(dirname "$pick")" && pwd)
    name=$(basename "$pick")
    name=${name%.part-[0-9][0-9]}
elif [ -n "$pick" ]; then
    O=$B/out
    name=badger-data-$pick.tgz.gpg
else
    O=$B/out
    name=$(archives "$O" 'badger-data-*.tgz.gpg' | head -1)
fi
file=""
if [ -n "$name" ]; then file=$(whole "$O" "$name"); fi
if [ -z "$file" ]; then
    echo "No backup found${pick:+ for $pick}. Download that night's badger-data file from the Drive backup folder into $B/out/ (with its pictures archives, see the README) and run again."
    exit 1
fi

src=$O/$name
[ -f "$src" ] || src=$O/$name.part-00
age_h=$(python3 -c 'import os,sys,time; print(int((time.time()-os.path.getmtime(sys.argv[1]))//3600))' "$src")
echo "Backup: $name, made ${age_h} h ago"
[ "$age_h" -lt 24 ] || echo "NOTE: this copy is older than 24 hours."

decrypt "$file" "$W/data.tgz"
S=$W/x/opt/badger-scan/data
mkdir -p "$S"
missing=0
if tar -tzf "$W/data.tgz" badger-backup/LAYOUT > /dev/null 2>&1; then
    # Records and pictures apart: the pictures first, then the records over them.
    tar -xzf "$W/data.tgz" -C "$W/m" badger-backup
    night=$(cat "$W/m/badger-backup/DATE")
    list=$W/m/badger-backup/pictures.sha256
    full=""
    for f in $(archives "$O" 'badger-pictures-2*.tgz.gpg'); do
        if [[ ! "${f:16:10}" > "$night" ]]; then
            full=$f
            break
        fi
    done
    used=""
    if [ -n "$full" ]; then
        used=$full
        for f in $(archives "$O" 'badger-pictures-new-*.tgz.gpg' | sort); do
            d=${f:20:10}
            if [[ ! "$d" < "${full:16:10}" ]] && [[ ! "$d" > "$night" ]]; then used="$used $f"; fi
        done
        for f in $used; do
            decrypt "$(whole "$O" "$f")" "$W/pics.tgz"
            tar -xzf "$W/pics.tgz" -C "$S"
            rm -f "$W/pics.tgz" "$W/joined/$f"
        done
    fi
    echo "Pictures: ${used:-no pictures archive found in $O}"
    # Every picture of that night that belongs to what is restored must be there, unchanged.
    : > "$W/want"
    for p in $parts; do
        if [ "$p" = "." ]; then
            cat "$list" > "$W/want"
        else
            awk -v p="./$p" '{ n = substr($0, 67) } n == p || index(n, p "/") == 1' "$list" >> "$W/want"
        fi
    done
    if [ -s "$W/want" ]; then
        good=$( (cd "$S" && sha256sum -c "$W/want" 2> /dev/null || true) | grep -c ': OK$' || true)
        missing=$(($(wc -l < "$W/want") - good))
    fi
    echo "Pictures of that night for $app: $(wc -l < "$W/want" | tr -d ' ') listed, $missing missing or different"
    if [ "$missing" -gt 0 ] && [ "$partial" = 0 ]; then
        echo "Not restoring: $missing pictures of $night are in none of the pictures archives in $O."
        echo "That night needs the newest badger-pictures-<date>.tgz.gpg dated $night or earlier and every badger-pictures-new-<date>.tgz.gpg from that date to $night (all parts). Download them from the Drive backup folder into $O/ and run again, or add --partial to go on without those pictures."
        exit 1
    fi
    if [ -n "$extract" ]; then
        tar -xzf "$W/data.tgz" -C "$W/x"
        rm -rf "${W:?}/x/badger-backup"
    else
        tar -xzf "$W/data.tgz" -C "$W/x" opt/badger-scan/data
    fi
else
    # A night from before the split: one archive with everything.
    echo "Pictures: inside the data file (a night from before records and pictures were split)"
    if [ -n "$extract" ]; then
        tar -xzf "$W/data.tgz" -C "$W/x"
    else
        tar -xzf "$W/data.tgz" -C "$W/x" opt/badger-scan/data
    fi
fi
rm -f "$W/data.tgz"

if [ -n "$extract" ]; then
    if [ -e "$extract" ] && [ -n "$(ls -A "$extract" 2> /dev/null)" ]; then
        echo "$extract is not empty: give a new folder."
        exit 1
    fi
    mkdir -p "$extract"
    cp -a "$W/x/." "$extract/"
    echo "Unpacked $name into $extract ($(find "$extract/opt/badger-scan/data" -type f | wc -l | tr -d ' ') data files). Nothing live was touched."
    exit 0
fi

for p in $parts; do
    if [ ! -e "$S/$p" ]; then
        echo "The backup has no $p: nothing to restore for $app."
        exit 1
    fi
done
# shellcheck disable=SC2086
echo "Restores for $app: $(cd "$S" && du -sh $parts | awk '{print $2" ("$1")"}' | paste -sd' ' -)"
if [ "$check" = 1 ]; then
    echo "Check only: nothing changed."
    exit 0
fi

# The safety copy of what is there now. Without it nothing is replaced.
mkdir -p "$B/before-restore"
stamp=$(date -u +%Y%m%dT%H%M%SZ)
there=""
for p in $parts; do
    if [ -e "$D/$p" ]; then there="$there $p"; fi
done
if [ -n "$there" ]; then
    rc=0
    # shellcheck disable=SC2086
    (cd "$D" && tar -czf "$B/before-restore/$app-$stamp.tgz" $there) || rc=$?
    if [ "$rc" -gt 1 ] || ! tar -tzf "$B/before-restore/$app-$stamp.tgz" > /dev/null; then
        echo "The safety copy of the current data could not be made (disk full?): nothing was changed."
        exit 1
    fi
    chmod 600 "$B/before-restore/$app-$stamp.tgz"
    echo "Safety copy of the current data: $B/before-restore/$app-$stamp.tgz"
else
    echo "Nothing of $app is there now: no safety copy to make."
fi

systemctl stop badger-scan
for p in $parts; do
    if [ "$p" = "." ]; then
        find "${D:?}" -mindepth 1 -maxdepth 1 -exec rm -rf {} +
        cp -a "$S"/. "$D"/
    else
        rm -rf "${D:?}/${p:?}"
        cp -a "$S/$p" "$D/$p"
    fi
done
[ -n "$FS" ] || chown -R badger:badger "$D"
systemctl start badger-scan

code=000
for _ in $(seq 1 20); do
    code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8081/ || true)
    [ "$code" != "000" ] && break
    sleep 1
done
if systemctl is-active --quiet badger-scan && [ "$code" != "000" ]; then
    echo "Done: $app restored from $name; Badger is up (HTTP $code)."
else
    echo "Badger did not come back: journalctl -u badger-scan -n 50. Undo: tar xzf $B/before-restore/$app-$stamp.tgz -C $D"
    exit 1
fi
