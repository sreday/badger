#!/bin/bash
# Badger nightly backup (root, from badger-backup.timer).
#
# Two kinds of archive, so the nightly upload stays small however many
# pictures the tools collect:
#
#   badger-data-<date>.tgz.gpg          every night: the records (JSON, JSONL,
#       CSV, keys, settings), the settings file, the web-server and service
#       configuration and these scripts. A few MB. It also carries the list
#       of every picture there was that night (with checksums), so a restore
#       can prove it has them all.
#   badger-pictures-<date>.tgz.gpg      every picture, on the 1st, 8th, 15th
#       and 22nd of the month (and on the first run, and when one was missed).
#   badger-pictures-new-<date>.tgz.gpg  the other nights, only when there are
#       pictures that no earlier pictures archive since the last full one
#       holds. No new picture, no file.
#
# A full restore of a night = that night's badger-data + the newest
# badger-pictures at or before it + every badger-pictures-new between the
# two (restore.sh does this). "Picture" means a picture by its ending, or
# any other file over 512 KB that is not .json/.jsonl/.csv/.txt/.md; the
# program's --check-data uses the same rule.
#
# Everything is encrypted with the passphrase file next to this script (gpg,
# AES-256) and sent to a private Drive folder through a small web app whose
# address and token are in the conf file next to this script (URL=, TOKEN=).
# Neither the passphrase nor conf is in any archive, and neither is in the
# repository. A file over 30 MB goes up as <name>.part-00, .part-01, ...
# The running program is sent too, whenever it changed.
#
#   backup.sh           the nightly run
#   backup.sh --full    the same, with a full pictures archive whatever the day
#   backup.sh --local   pack and encrypt only: nothing sent, nothing noted
set -euo pipefail
umask 077
export LC_ALL=C
FS=${BADGER_FS:-} # another root folder, for the tests
D=$FS/opt/badger-scan
B=$D/backup
O=$B/out
S=$B/state
URL=""
TOKEN=""
# shellcheck disable=SC1091
[ -f "$B/conf" ] && . "$B/conf"
mkdir -p "$O" "$S"
STAMP=${BADGER_TODAY:-$(date -u +%F)}
PART=${BADGER_PART:-30000000}
local_only=0
want_full=0
for a in "$@"; do
    case $a in
        --local) local_only=1 ;;
        --full) want_full=1 ;;
        *)
            sed -n '2,33p' "$0"
            exit 2
            ;;
    esac
done
WORK=$(mktemp -d /tmp/badger-backup.XXXXXX)
trap 'rm -rf "${WORK:?}"' EXIT

note() { echo "$(date -u +%FT%TZ) $*"; }
state() { printf '{"at":"%s","ok":%s,"note":"%s"}\n' "$(date -u +%FT%TZ)" "$1" "$2" > "$S/last.json"; }
size() { wc -c < "$1" | tr -d ' '; }

encrypt() { # encrypt <in> <out>
    gpg --batch --yes --quiet --pinentry-mode loopback --passphrase-file "$B/pass" \
        --symmetric --cipher-algo AES256 --s2k-digest-algo SHA512 --s2k-count 65011712 -o "$2" "$1"
}

upload() { # upload <file>: prints the web app's answer
    base64 < "$1" | tr -d '\n' | curl -sS -L --fail --max-time 900 -H 'Content-Type: text/plain' \
        --data-binary @- "$URL?token=$TOKEN&name=$(basename "$1")"
}

sent() { # sent <file>: upload and check the size the web app reports
    local want got
    want=$(size "$1")
    got=$(upload "$1" | sed -n 's/.*"size":\([0-9]*\).*/\1/p')
    [ "$got" = "$want" ]
}

# sent_parts <file>: the web app takes about 50 MB a request and the upload
# is base64 (x1.33), so a file over 30 MB goes up as parts (restore.sh joins
# them; by hand: cat <name>.part-* > <name>).
sent_parts() {
    if [ "$(size "$1")" -le "$PART" ]; then
        sent "$1"
        return
    fi
    local d p
    d=$(mktemp -d "$WORK/parts.XXXX")
    split -b "$PART" -d -a 2 "$1" "$d/$(basename "$1").part-"
    for p in "$d"/*; do sent "$p" || return 1; done
}

# What counts as a picture (see the top). Kept in step with isPicture in
# snout/checkdata.go.
PIC=(\( -iname '*.jpg' -o -iname '*.jpeg' -o -iname '*.png' -o -iname '*.gif' -o -iname '*.webp'
    -o -iname '*.ico' -o -iname '*.svg' -o -iname '*.avif' -o -iname '*.bmp' -o -iname '*.tif'
    -o -iname '*.tiff' -o -iname '*.heic' \)
    -o \( -size +512k ! -iname '*.json' ! -iname '*.jsonl' ! -iname '*.csv' ! -iname '*.txt' ! -iname '*.md' \))

# pack <archive> <folder> <list of names, NUL-separated> [<folder> <names...>]
# The second folder's names are added after the list (the list of pictures
# that rides with the records). tar's exit 1 is "a file changed while it was
# read" (the server is running): fine. Anything above is a failure.
pack() {
    local out=$1 dir=$2 list=$3 rc=0
    shift 3
    tar -cf "$out.tar" -C "$dir" --no-recursion --null -T "$list" || rc=$?
    if [ "$rc" -le 1 ] && [ $# -gt 1 ]; then
        dir=$1
        shift
        tar -rf "$out.tar" -C "$dir" "$@" || rc=2
    fi
    if [ "$rc" -le 1 ]; then gzip -c "$out.tar" > "$out" || rc=2; fi
    rm -f "$out.tar"
    [ "$rc" -le 1 ] && tar -tzf "$out" > /dev/null
}

# --- 1. The pictures there are now, with checksums ---------------------------
mkdir -p "$D/data" "$WORK/meta/badger-backup"
NOW=$WORK/meta/badger-backup/pictures.sha256
(cd "$D/data" && find . -type f ! -name '*.tmp' \( "${PIC[@]}" \) -print0) | sort -z > "$WORK/pics.z"
: > "$NOW"
if [ -s "$WORK/pics.z" ]; then
    # a picture deleted in this very second is simply not listed
    (cd "$D/data" && xargs -0 sha256sum < "$WORK/pics.z" 2> /dev/null || true) | sort > "$NOW"
fi
echo 2 > "$WORK/meta/badger-backup/LAYOUT"
echo "$STAMP" > "$WORK/meta/badger-backup/DATE"

# --- 2. The records ----------------------------------------------------------
records_list() {
    local f
    (
        cd "${FS:-/}"
        find opt/badger-scan/data \( -type d -o -type f ! -name '*.tmp' ! \( "${PIC[@]}" \) \) -print0
        for f in opt/badger-scan/env etc/caddy/Caddyfile \
            etc/systemd/system/badger-scan.service \
            etc/systemd/system/badger-backup.service etc/systemd/system/badger-backup.timer \
            etc/systemd/system/badger-watchdog.service etc/systemd/system/badger-watchdog.timer \
            etc/systemd/system/badger-restore-drill.service etc/systemd/system/badger-restore-drill.timer \
            opt/badger-scan/backup/backup.sh opt/badger-scan/backup/restore.sh \
            opt/badger-scan/backup/watchdog.sh opt/badger-scan/backup/restore-drill.sh; do
            if [ -f "$f" ]; then printf '%s\0' "$f"; fi
        done
        if [ -d etc/systemd/system/badger-scan.service.d ]; then
            find etc/systemd/system/badger-scan.service.d -type f -print0
        fi
    ) > "$WORK/records.z"
}
DATA=$WORK/badger-data-$STAMP.tgz
ok=0
for try in 1 2; do # a file renamed away between the listing and the read: list again
    records_list
    if pack "$DATA" "${FS:-/}" "$WORK/records.z" "$WORK/meta" badger-backup/LAYOUT badger-backup/DATE badger-backup/pictures.sha256; then
        ok=1
        break
    fi
    note "packing the records failed (try $try)"
    sleep 2
done
if [ "$ok" != 1 ]; then
    state false "packing the records failed"
    exit 1
fi
encrypt "$DATA" "$O/badger-data-$STAMP.tgz.gpg"
records_bytes=$(size "$O/badger-data-$STAMP.tgz.gpg")
note "packed badger-data-$STAMP.tgz.gpg ($records_bytes bytes, $(tar -tzf "$DATA" | wc -l | tr -d ' ') entries, $(wc -l < "$NOW" | tr -d ' ') pictures listed)"

# --- 3. The pictures: all of them, or the new ones ---------------------------
# state/pictures.sent      every picture (checksum + name) that the last full
#                          archive and the "new" archives since hold
# state/pictures.full      the date of that full archive
# state/pictures.base      pictures.sent as it was before today's first run:
#                          a second run on the same day makes today's "new"
#                          archive again with everything new today, so the
#                          file of that name on Drive is never the lesser one
full_due() { # a full day (1, 8, 15, 22) since the last full one, or over 8 days
    python3 - "$1" "$STAMP" << 'PY'
import datetime, sys
last, today = (datetime.date.fromisoformat(a) for a in sys.argv[1:3])
days = (today - last).days
due = days > 8 or any((last + datetime.timedelta(d)).day in (1, 8, 15, 22) for d in range(1, days + 1))
sys.exit(0 if due else 1)
PY
}
kind=new
last_full=$(cat "$S/pictures.full" 2> /dev/null || true)
if [ "$want_full" = 1 ] || [ ! -f "$S/pictures.sent" ] || [ -z "$last_full" ] || full_due "$last_full"; then
    kind=full
fi
if [ "$local_only" = 0 ] && [ "$(cat "$S/pictures.base.date" 2> /dev/null || true)" != "$STAMP" ]; then
    cp "$S/pictures.sent" "$S/pictures.base" 2> /dev/null || : > "$S/pictures.base"
    echo "$STAMP" > "$S/pictures.base.date"
fi
PICS=""
pictures_note="no new pictures"
if [ "$kind" = full ]; then
    cp "$NOW" "$WORK/pics.lines"
    PICS=$O/badger-pictures-$STAMP.tgz.gpg
else
    base=$S/pictures.base
    [ -f "$base" ] || base=$S/pictures.sent
    sort "$base" | comm -13 - "$NOW" > "$WORK/pics.lines"
    PICS=$O/badger-pictures-new-$STAMP.tgz.gpg
fi
n_pics=$(wc -l < "$WORK/pics.lines" | tr -d ' ')
if [ "$n_pics" -gt 0 ]; then
    cut -c67- "$WORK/pics.lines" | tr '\n' '\0' > "$WORK/pics.pack.z"
    P=$WORK/pictures.tgz
    if ! pack "$P" "$D/data" "$WORK/pics.pack.z"; then
        state false "packing the pictures failed"
        note "packing the pictures FAILED"
        exit 1
    fi
    if [ "$(tar -tzf "$P" | wc -l | tr -d ' ')" != "$n_pics" ]; then
        state false "the pictures archive is not complete"
        note "the pictures archive holds fewer files than listed"
        exit 1
    fi
    encrypt "$P" "$PICS"
    pictures_note="$kind pictures archive, $n_pics pictures, $(size "$PICS") bytes"
    note "packed $(basename "$PICS") ($pictures_note)"
else
    PICS=""
    if [ "$kind" = full ]; then pictures_note="no pictures"; fi
    note "$pictures_note: no pictures archive tonight"
fi

# What stays on this machine: 14 nights of records, the last 3 full pictures
# archives and the "new" ones since the oldest of those.
names() { find "$O" -maxdepth 1 -type f -name "$1" | sed 's|.*/||' | sort -r; }
names 'badger-data-*.tgz.gpg' | tail -n +15 | while read -r f; do rm -f "${O:?}/${f:?}"; done
oldest_full=$(names 'badger-pictures-2*.tgz.gpg' | sed -n '3p')
if [ -n "$oldest_full" ]; then
    names 'badger-pictures-*.tgz.gpg' | while read -r f; do
        d=$(echo "$f" | sed 's/^badger-pictures-\(new-\)\{0,1\}\(.\{10\}\).*/\2/')
        if [[ "$d" < "${oldest_full:16:10}" ]]; then rm -f "${O:?}/${f:?}"; fi
    done
fi

pictures_done() { # tonight's pictures archive is safe: note what it holds
    if [ "$kind" = full ]; then
        cp "$NOW" "$S/pictures.sent"
        echo "$STAMP" > "$S/pictures.full"
        cp "$NOW" "$S/pictures.base" # a second run today starts from the full one
    elif [ -n "$PICS" ]; then
        sort -u "$S/pictures.sent" "$WORK/pics.lines" > "$WORK/sent.new"
        cp "$WORK/sent.new" "$S/pictures.sent"
    fi
}

if [ "$local_only" = 1 ]; then
    note "local run: nothing sent"
    exit 0
fi
if [ -z "$URL" ] || [ -z "$TOKEN" ]; then
    pictures_done
    state false "not connected to Drive yet"
    note "no upload address in the conf file yet: nothing sent"
    exit 0
fi

# --- 4. Send ------------------------------------------------------------------
if ! sent_parts "$O/badger-data-$STAMP.tgz.gpg"; then
    state false "the records upload failed"
    note "upload of the records FAILED"
    exit 1
fi
note "records sent to Drive"
if [ -n "$PICS" ]; then
    if ! sent_parts "$PICS"; then
        state false "the pictures upload failed (the records went through)"
        note "upload of the pictures FAILED"
        exit 1
    fi
    note "pictures sent to Drive"
fi
pictures_done

# The program, when it is not the one sent last time.
if [ -f "$D/badger-scan" ]; then
    SHA=$(sha256sum "$D/badger-scan" | cut -c1-64)
    if [ "$SHA" != "$(cat "$S/program.sha" 2> /dev/null || true)" ]; then
        P="$WORK/badger-program-$STAMP-${SHA:0:8}.gz"
        gzip -c "$D/badger-scan" > "$P"
        encrypt "$P" "$P.gpg"
        if sent "$P.gpg"; then
            echo "$SHA" > "$S/program.sha"
            note "program sent to Drive (${SHA:0:8})"
        else
            state false "the program upload failed (the data went through)"
            note "upload of the program FAILED"
            exit 1
        fi
    fi
fi
state true "records sent ($records_bytes bytes); $pictures_note"
