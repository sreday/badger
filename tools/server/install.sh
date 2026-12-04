#!/bin/bash
# Puts the server's platform scripts and their systemd units in place, from
# this folder. Run by hand on the server, as root; the deploy never runs it.
#
#   sudo bash install.sh          install what differs
#   sudo bash install.sh --dry    say what would change, change nothing
#
# Scripts go to /opt/badger-scan/backup/ (root only), units to
# /etc/systemd/system/. Whatever a file replaces is kept first, in
# /opt/badger-scan/backup/replaced/<time>/, and the last line says how to
# put it back. The conf file (the web app's address and token) and the
# passphrase file are never read, written or copied by this script.
set -euo pipefail
umask 077
FS=${BADGER_FS:-} # another root folder, for the tests
B=$FS/opt/badger-scan/backup
U=$FS/etc/systemd/system
here=$(cd "$(dirname "$0")" && pwd)
dry=0
case ${1:-} in
    "") ;;
    --dry) dry=1 ;;
    *)
        sed -n '2,12p' "$0"
        exit 2
        ;;
esac
if [ -z "$FS" ] && [ "$(id -u)" != 0 ]; then
    echo "Run it as root: sudo bash $0"
    exit 1
fi

SCRIPTS="backup.sh restore.sh watchdog.sh restore-drill.sh"
UNITS="badger-backup.service badger-backup.timer badger-watchdog.service badger-watchdog.timer badger-restore-drill.service badger-restore-drill.timer"

# Nothing half-written goes live: every file must be here and every script must parse.
for f in $SCRIPTS $UNITS; do
    if [ ! -f "$here/$f" ]; then
        echo "NOT INSTALLED: $f is missing from $here"
        exit 1
    fi
done
for f in $SCRIPTS; do
    if ! bash -n "$here/$f"; then
        echo "NOT INSTALLED: $f does not parse"
        exit 1
    fi
done

keep=$B/replaced/$(date -u +%Y%m%dT%H%M%SZ)
changed=""
kept=""
# put <file> <folder> <mode>
put() {
    local f=$1 dir=$2 mode=$3
    if [ -f "$dir/$f" ] && cmp -s "$here/$f" "$dir/$f"; then
        echo "same      $dir/$f"
        return
    fi
    changed="$changed $f"
    if [ "$dry" = 1 ]; then
        if [ -f "$dir/$f" ]; then echo "would replace $dir/$f"; else echo "would add     $dir/$f"; fi
        return
    fi
    if [ -f "$dir/$f" ]; then
        mkdir -p "$keep"
        cp -p "$dir/$f" "$keep/$f"
        kept="$kept $f"
        echo "replaced  $dir/$f (the old one: $keep/$f)"
    else
        echo "added     $dir/$f"
    fi
    install -m "$mode" "$here/$f" "$dir/$f"
}
mkdir -p "$B" "$U"
for f in $SCRIPTS; do put "$f" "$B" 700; done
for f in $UNITS; do put "$f" "$U" 644; done

for f in conf pass; do
    [ -f "$B/$f" ] || echo "NOTE: $B/$f is not there. The backup needs it (see the README); it is not in the repository."
done

if [ "$dry" = 1 ]; then
    echo "Dry run: nothing changed.${changed:+ Would change:$changed}"
    exit 0
fi
if [ -n "$changed" ]; then
    systemctl daemon-reload
    for f in $changed; do
        case $f in
            *.timer) systemctl is-enabled --quiet "$f" 2> /dev/null && systemctl restart "$f" ;;
        esac
    done
fi
systemctl enable --now badger-backup.timer badger-watchdog.timer badger-restore-drill.timer
echo "Installed.${changed:+ Changed:$changed.}"
if [ -n "$kept" ]; then
    echo "To put the old files back: for f in$kept; do case \$f in *.sh) sudo install -m 700 $keep/\$f $B/\$f ;; *) sudo install -m 644 $keep/\$f $U/\$f ;; esac; done; sudo systemctl daemon-reload"
fi
