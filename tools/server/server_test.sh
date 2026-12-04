#!/usr/bin/env bash
# Tests for the server scripts in this folder, on a pretend server in a
# temporary folder (BADGER_FS): nothing here touches a real server, Drive or
# the network.   bash tools/server/server_test.sh
#
# curl and systemctl are stand-ins: "Drive" is a folder that takes the same
# file names the real receiving web app takes, and refuses the others. gpg is
# the real one when the machine has it, a stand-in otherwise. The program
# (for the drill's --check-data) is built from this repo.
set -uo pipefail
export LC_ALL=C
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp:?}"' EXIT
export PATH="$PATH:/usr/local/go/bin"

mkdir "$tmp/bin" "$tmp/gnupg"
chmod 700 "$tmp/gnupg"
export GNUPGHOME="$tmp/gnupg"

cat > "$tmp/bin/curl" << 'FAKE'
#!/usr/bin/env bash
# The backup web app (upload: ...&name=<file>, alert: alert=<text>) and Badger's own port.
args="$*"
case "$args" in
*127.0.0.1*)
	printf '%s' "${FAKE_HTTP:-200}"
	[ "${FAKE_HTTP:-200}" != 000 ] || exit 7
	;;
*alert=*)
	echo "$args" | sed 's/.*alert=//; s/ -o .*//' >> "$FAKE_DRIVE/alerts"
	;;
*name=*)
	name="${args##*name=}"
	# The names the receiving web app takes.
	if ! echo "$name" | grep -Eq '^badger-(data-[0-9]{4}-[0-9]{2}-[0-9]{2}\.tgz|pictures-(new-)?[0-9]{4}-[0-9]{2}-[0-9]{2}\.tgz|program-[0-9]{4}-[0-9]{2}-[0-9]{2}-[0-9a-f]+\.gz)\.gpg(\.part-[0-9]{2})?$'; then
		echo "fake Drive: refused the name $name" >&2
		exit 22
	fi
	if [ -n "${FAKE_DRIVE_FAIL:-}" ] && echo "$name" | grep -q "$FAKE_DRIVE_FAIL"; then
		cat > /dev/null
		exit 22
	fi
	python3 -c 'import base64, sys; open(sys.argv[1], "wb").write(base64.b64decode(sys.stdin.read()))' "$FAKE_DRIVE/$name"
	printf '{"ok":true,"size":%s}' "$(wc -c < "$FAKE_DRIVE/$name" | tr -d ' ')"
	;;
*)
	echo "fake curl: unexpected call: $args" >&2
	exit 99
	;;
esac
FAKE
cat > "$tmp/bin/systemctl" << 'FAKE'
#!/usr/bin/env bash
echo "$*" >> "$FAKE_SYSTEMCTL"
FAKE
if ! command -v gpg > /dev/null; then
	cat > "$tmp/bin/gpg" << 'FAKE'
#!/usr/bin/env bash
# Stand-in for gpg where there is none: marks the file instead of encrypting it.
out="" dec=0 in=""
while [ $# -gt 0 ]; do
	case $1 in
	-o) out=$2; shift ;;
	-d) dec=1 ;;
	--passphrase-file) [ -s "$2" ] || exit 2; shift ;;
	--pinentry-mode | --cipher-algo | --s2k-digest-algo | --s2k-count) shift ;;
	-*) ;;
	*) in=$1 ;;
	esac
	shift
done
if [ "$dec" = 1 ]; then
	[ "$(head -c 8 "$in")" = FAKEGPG1 ] || { echo "gpg: not an encrypted file" >&2; exit 2; }
	tail -c +9 "$in" > "$out"
else
	{ printf FAKEGPG1; cat "$in"; } > "$out"
fi
FAKE
	echo "note: no gpg on this machine, using a stand-in"
fi
chmod +x "$tmp/bin"/*
export PATH="$tmp/bin:$PATH"

have_bin=0
if command -v go > /dev/null && (cd "$repo" && go build -o "$tmp/badger-scan" ./snout); then
	have_bin=1
else
	echo "note: no Go here, the drill tests are skipped"
fi

fails=0
ok() { echo "ok   $1"; }
bad() {
	echo "FAIL $1"
	fails=$((fails + 1))
}
# is <name> <command...>: passes when the command does
is() {
	local name=$1
	shift
	if "$@" > /dev/null 2>&1; then ok "$name"; else bad "$name"; fi
}
isnt() {
	local name=$1
	shift
	if "$@" > /dev/null 2>&1; then bad "$name"; else ok "$name"; fi
}
# snap <folder>: one line that changes when any file in it does
snap() { (cd "$1" && find . -type f | sort | xargs sha256sum | sha256sum); }
count() { find "$1" -maxdepth 1 -name "$2" | wc -l | tr -d ' '; }
dec() { gpg --batch --quiet --pinentry-mode loopback --passphrase-file "$B/pass" -d -o "$2" "$1"; }
# entries <encrypted archive>: the files in it
entries() {
	rm -f "$tmp/e.tgz"
	dec "$1" "$tmp/e.tgz" && tar -tzf "$tmp/e.tgz" | grep -v '/$'
}

# new_fs <n>: a pretend server with data of every tool, the scripts installed
new_fs() {
	fs="$tmp/fs$1"
	export BADGER_FS="$fs" FAKE_DRIVE="$tmp/drive$1" FAKE_SYSTEMCTL="$tmp/systemctl$1.log"
	export BADGER_PART=250000 FAKE_HTTP=200
	unset FAKE_DRIVE_FAIL
	B="$fs/opt/badger-scan/backup"
	D="$fs/opt/badger-scan/data"
	mkdir -p "$B" "$D" "$fs/etc/caddy" "$fs/etc/systemd/system" "$FAKE_DRIVE"
	: > "$FAKE_SYSTEMCTL"
	printf 'URL=http://drive.test/app\nTOKEN=test-token\n' > "$B/conf"
	echo "a test passphrase, not a real one" > "$B/pass"
	echo "SETTING=1" > "$fs/opt/badger-scan/env"
	echo "example.test { }" > "$fs/etc/caddy/Caddyfile"
	echo "[Unit]" > "$fs/etc/systemd/system/badger-scan.service"
	[ "$have_bin" = 0 ] || cp "$tmp/badger-scan" "$fs/opt/badger-scan/badger-scan"
	bash "$here/install.sh" > "$tmp/install$1.log" 2>&1 || bad "install.sh on a new machine"
}
some_data() {
	mkdir -p "$D/events/evt-1" "$D/checkins" "$D/faces" "$D/snore/photos" "$D/snort/speakers" "$D/snap" "$D/snoop/calls" "$D/snitch"
	echo '[]' > "$D/sponsors.json"
	echo "0123456789abcdef0123456789abcdef0123456789abcdef" > "$D/secret"
	printf '{"scan_id":"a"}\n{"scan_id":"b"}\n' > "$D/events/evt-1/leads.jsonl"
	printf 'id,name\n1,Jane Doe\n' > "$D/checkins/evt-1.csv"
	echo '[]' > "$D/sniff_sessions.json"
	echo '[]' > "$D/snap/threads.json"
	echo '{"id":"c1"}' > "$D/snoop/calls/c1.json"
	echo '{}' > "$D/snore/state.json"
	echo '{}' > "$D/snort/state.json"
	echo "face" > "$D/faces/a.jpg"
	echo "photo one" > "$D/snore/photos/p1.png"
	echo "photo two" > "$D/snore/photos/p2.JPG"
	head -c 600000 /dev/urandom > "$D/snort/speakers/upload" # large, no ending: goes with the pictures
}
backup() { # backup <date> [arguments]
	local day=$1
	shift
	BADGER_TODAY=$day bash "$B/backup.sh" "$@" > "$tmp/backup.log" 2>&1
}

# ----------------------------------------------------------------- the backup
new_fs 1
is "install.sh puts the four scripts and six units in place" test -x "$B/backup.sh" -a -x "$B/restore.sh" -a -x "$B/watchdog.sh" -a -x "$B/restore-drill.sh" -a -f "$fs/etc/systemd/system/badger-restore-drill.timer"
some_data

is "night 1: the backup runs" backup 2026-12-05
is "night 1: records on Drive" test -f "$FAKE_DRIVE/badger-data-2026-12-05.tgz.gpg"
is "night 1: all pictures on Drive, in parts (over the part size)" test -f "$FAKE_DRIVE/badger-pictures-2026-12-05.tgz.gpg.part-00" -a -f "$FAKE_DRIVE/badger-pictures-2026-12-05.tgz.gpg.part-02"
cat "$FAKE_DRIVE"/badger-pictures-2026-12-05.tgz.gpg.part-* > "$tmp/joined.gpg"
is "night 1: the parts join to the file kept on the server" cmp "$tmp/joined.gpg" "$B/out/badger-pictures-2026-12-05.tgz.gpg"
entries "$B/out/badger-data-2026-12-05.tgz.gpg" > "$tmp/list"
is "night 1: the records hold the records and the settings" grep -q 'opt/badger-scan/data/sponsors.json' "$tmp/list"
is "night 1: ... and the settings file and these scripts" grep -q -e 'opt/badger-scan/env' -e 'opt/badger-scan/backup/restore.sh' "$tmp/list"
isnt "night 1: no picture in the records" grep -q -e 'p1.png' -e 'p2.JPG' -e 'a.jpg' -e 'speakers/upload' "$tmp/list"
isnt "night 1: neither the passphrase nor the conf file in any archive" grep -q -e 'backup/pass' -e 'backup/conf' "$tmp/list"
is "night 1: the records carry the list of that night's pictures" grep -q 'badger-backup/pictures.sha256' "$tmp/list"
if [ "$have_bin" = 1 ]; then
	is "night 1: the program on Drive" test "$(count "$FAKE_DRIVE" 'badger-program-2026-12-05-*.gz.gpg')" = 1
fi
is "night 1: the state says ok" grep -q '"ok":true' "$B/state/last.json"
small=$(wc -c < "$B/out/badger-data-2026-12-05.tgz.gpg" | tr -d ' ')
if [ "$have_bin" = 0 ] && [ "$small" -lt 20000 ]; then ok "night 1: the records are small ($small bytes)"; elif [ "$have_bin" = 1 ]; then ok "night 1: records $small bytes"; else bad "the records are $small bytes"; fi

echo "photo three" > "$D/snore/photos/p3.png"
echo '[{"token":"t1","name":"Acme","pin":"1234"}]' > "$D/sponsors.json"
is "night 2: the backup runs" backup 2026-12-06
entries "$B/out/badger-pictures-new-2026-12-06.tgz.gpg" > "$tmp/list"
is "night 2: only the new picture goes up" test "$(cat "$tmp/list")" = "./snore/photos/p3.png"
is "night 2: no second full pictures archive" test "$(count "$FAKE_DRIVE" 'badger-pictures-2026-12-06*')" = 0
night2=$(snap "$D")
night2_snore=$(snap "$D/snore")

is "night 3: the backup runs" backup 2026-12-07
is "night 3: no new picture, no pictures file" test "$(count "$FAKE_DRIVE" 'badger-pictures-*2026-12-07*')" = 0
is "night 3: the records still go up" test -f "$FAKE_DRIVE/badger-data-2026-12-07.tgz.gpg"
echo "photo four" > "$D/snore/photos/p4.png"
backup 2026-12-07
echo "photo five" > "$D/faces/b.jpg"
backup 2026-12-07
entries "$FAKE_DRIVE/badger-pictures-new-2026-12-07.tgz.gpg" > "$tmp/list"
is "a second and third run the same day: that day's file holds all of the day's new pictures" test "$(sort "$tmp/list" | tr '\n' ' ')" = "./faces/b.jpg ./snore/photos/p4.png "

is "the 8th: the backup runs" backup 2026-12-08
is "the 8th: a full pictures archive again" test "$(count "$FAKE_DRIVE" 'badger-pictures-2026-12-08.tgz.gpg*')" -ge 1

echo "photo six" > "$D/snore/photos/p6.png"
export FAKE_DRIVE_FAIL=pictures
isnt "a pictures upload that fails: the run fails" backup 2026-12-09
is "... and the state says so" grep -q '"ok":false.*pictures upload failed' "$B/state/last.json"
unset FAKE_DRIVE_FAIL
is "the night after: the backup runs" backup 2026-12-10
entries "$FAKE_DRIVE/badger-pictures-new-2026-12-10.tgz.gpg" > "$tmp/list"
is "... and the picture that did not get through goes up now" grep -q 'p6.png' "$tmp/list"
night6=$(snap "$D")

# ---------------------------------------------------------------- the restore
rest_before=$( (cd "$D" && find . -type f ! -path './snore/*' | sort | xargs sha256sum | sha256sum))
rm -rf "${D:?}/snore/photos"
echo '{"cards":' > "$D/snore/state.json"
: > "$FAKE_SYSTEMCTL"
is "one app back to a night: restore.sh snore 2026-12-06" bash "$B/restore.sh" snore 2026-12-06
is "... its records and its pictures are that night's" test "$(snap "$D/snore")" = "$night2_snore"
rest_after=$( (cd "$D" && find . -type f ! -path './snore/*' | sort | xargs sha256sum | sha256sum))
is "... the other apps are not touched" test "$rest_before" = "$rest_after"
is "... a safety copy of what was there is kept" test "$(count "$B/before-restore" 'snore-*.tgz')" = 1
is "... the service was stopped and started" test "$(tr '\n' ' ' < "$FAKE_SYSTEMCTL")" = "stop badger-scan start badger-scan is-active --quiet badger-scan "

before=$(snap "$D")
isnt "everything, with no night given: refused" bash "$B/restore.sh" all
is "... and nothing changed" test "$(snap "$D")" = "$before"
is "everything back to a night: restore.sh all 2026-12-06" bash "$B/restore.sh" all 2026-12-06
is "... the whole folder is that night's" test "$(snap "$D")" = "$night2"
is "everything back to the last night" bash "$B/restore.sh" all 2026-12-10
is "... the whole folder is that night's" test "$(snap "$D")" = "$night6"

# The pictures archives of a night are not there: no restore, nothing touched.
mkdir "$tmp/alone"
cp "$B/out/badger-data-2026-12-10.tgz.gpg" "$tmp/alone/"
before=$(snap "$D")
bash "$B/restore.sh" snore "$tmp/alone/badger-data-2026-12-10.tgz.gpg" > "$tmp/out.log" 2>&1
is "a night whose pictures archives are missing: refused, and it says which files" grep -q 'Not restoring: .* pictures' "$tmp/out.log"
is "... and nothing changed" test "$(snap "$D")" = "$before"
is "... an app with no pictures restores from the records alone" bash "$B/restore.sh" snap "$tmp/alone/badger-data-2026-12-10.tgz.gpg"

# A new machine: only the passphrase and what Drive holds (parts not joined).
live_data=$D
new_fs 2
mkdir -p "$B/out"
cp "$tmp/drive1"/badger-data-* "$tmp/drive1"/badger-pictures-* "$B/out/"
is "a new machine: the newest night unpacks from Drive's files, parts and all" bash "$B/restore.sh" all --extract "$tmp/moved"
is "... the data is the old machine's" test "$(snap "$tmp/moved/opt/badger-scan/data")" = "$night6"
is "... with the settings file and the web-server configuration" test -f "$tmp/moved/opt/badger-scan/env" -a -f "$tmp/moved/etc/caddy/Caddyfile"
is "... and nothing was put in the new machine's data folder" test -z "$(ls -A "$D")"
isnt "--extract into a folder that has files: refused" bash "$B/restore.sh" all --extract "$tmp/moved"

# A night from before the split: one archive with everything in it.
mkdir "$tmp/old"
(cd "$tmp/fs1" && tar -czf "$tmp/old.tgz" opt/badger-scan/data opt/badger-scan/env)
gpg --batch --yes --quiet --pinentry-mode loopback --passphrase-file "$B/pass" --symmetric --cipher-algo AES256 -o "$tmp/old/badger-data-2026-11-30.tgz.gpg" "$tmp/old.tgz"
is "a night in the old single-file layout unpacks" bash "$B/restore.sh" all --extract "$tmp/oldout" "$tmp/old/badger-data-2026-11-30.tgz.gpg"
is "... with its pictures" test "$(snap "$tmp/oldout/opt/badger-scan/data")" = "$(snap "$live_data")"
some_data
is "... and restores an app" bash "$B/restore.sh" snore "$tmp/old/badger-data-2026-11-30.tgz.gpg"
is "... to that night's files" test "$(snap "$D/snore")" = "$(snap "$live_data/snore")"

# ------------------------------------------------------------------ the drill
if [ "$have_bin" = 1 ]; then
	new_fs 3
	some_data
	backup 2026-12-05 || bad "the backup before the drill"
	before=$(snap "$D")
	is "the drill on a good backup passes" bash "$B/restore-drill.sh"
	is "... writes its one line" grep -q '"ok":true.*unpacks and every tool loads' "$B/state/drill.json"
	isnt "... and stays quiet" test -e "$FAKE_DRIVE/alerts"
	is "... and the live data is untouched" test "$(snap "$D")" = "$before"
	is "... and leaves no working folder behind" test -z "$(find /tmp -maxdepth 1 -name 'badger-drill.*' -newer "$B/conf" 2> /dev/null)"

	# The incident: a backup that cannot be used, found by a machine, not on the day it is needed.
	cp "$D/snore/state.json" "$tmp/state.good"
	echo '{"cards":{"x":[' > "$D/snore/state.json"
	backup 2026-12-06 || bad "the backup of the damaged data"
	cp "$tmp/state.good" "$D/snore/state.json"
	before=$(snap "$D")
	isnt "the drill on a backup with a file that does not parse fails" bash "$B/restore-drill.sh"
	is "... says so in its line" grep -q '"ok":false.*does not load' "$B/state/drill.json"
	is "... alerts, naming the tool" grep -q 'restore drill failed: .*check-data snore' "$FAKE_DRIVE/alerts"
	is "... writes the incident down" grep -q 'ALERT: restore drill failed' "$B/state/incidents.log"
	is "... and the live data is untouched" test "$(snap "$D")" = "$before"

	rm -f "$FAKE_DRIVE/alerts"
	backup 2026-12-07 || bad "a good backup again"
	is "a good backup again: the drill passes" bash "$B/restore-drill.sh"
	rm -f "$B/out"/badger-pictures-*
	isnt "the pictures archives are gone: the drill fails" bash "$B/restore-drill.sh"
	is "... and alerts" grep -q 'restore drill failed: .*does not unpack' "$FAKE_DRIVE/alerts"

	rm -f "$FAKE_DRIVE/alerts"
	backup 2026-12-08 || bad "a good backup again (2)"
	for i in 1 2 3 4 5 6 7 8 9 10 11 12; do echo "new $i" > "$D/faces/n$i.jpg"; done
	is "live a little ahead of the backup: fine" env DRILL_SLACK=20 bash "$B/restore-drill.sh"
	isnt "live far ahead of the backup: the drill fails" env DRILL_SLACK=5 DRILL_SLACK_PCT=1 bash "$B/restore-drill.sh"
	is "... and alerts with the counts" grep -q 'far fewer files than live: snout has' "$FAKE_DRIVE/alerts"

	rm -f "$FAKE_DRIVE/alerts"
	python3 -c 'import os, sys, time; t = time.time() - 30 * 3600; [os.utime(os.path.join(sys.argv[1], f), (t, t)) for f in os.listdir(sys.argv[1])]' "$B/out"
	isnt "the newest backup is 30 hours old: the drill fails" bash "$B/restore-drill.sh"
	is "... and alerts that the nightly backup is not running" grep -q 'more than 26 hours old' "$FAKE_DRIVE/alerts"

	printf '#!/bin/sh\necho "LUMA_API_KEY is required" >&2\nexit 1\n' > "$tmp/oldprogram"
	chmod +x "$tmp/oldprogram"
	backup 2026-12-09 || bad "a good backup again (3)"
	env BADGER_BIN="$tmp/oldprogram" bash "$B/restore-drill.sh" > /dev/null 2>&1
	is "a program from before --check-data: the drill says to deploy first" grep -q 'does not know --check-data' "$B/state/drill.json"
fi

# --------------------------------------------------------------- the watchdog
new_fs 4
some_data
backup 2026-12-05 || bad "the backup before the watchdog"
before=$(snap "$D")
: > "$FAKE_SYSTEMCTL"
export FAKE_HTTP=000
for i in 1 2 3 4 5 6; do bash "$B/watchdog.sh" > /dev/null 2>&1; done
export FAKE_HTTP=200
is "Badger down for six checks: the data is untouched" test "$(snap "$D")" = "$before"
is "... one restart" test "$(tr '\n' ' ' < "$FAKE_SYSTEMCTL")" = "restart badger-scan "
is "... one alert, and it says no data was touched" test "$(grep -c 'No data was touched' "$FAKE_DRIVE/alerts")" = 1
isnt "... and no restore" grep -q 'Restoring' "$B/state/incidents.log"
echo '{"broken' > "$D/snort/state.json"
bash "$B/watchdog.sh" > /dev/null 2>&1
isnt "a corrupt file seen once: nothing restored yet" grep -q 'Restoring' "$B/state/incidents.log"
bash "$B/watchdog.sh" > /dev/null 2>&1
is "seen twice: that one app is restored (Snort is watched too)" grep -q 'snort: .*Restored automatically' "$B/state/incidents.log"
is "... and the data is last night's again" test "$(snap "$D")" = "$before"

# ---------------------------------------------------------------- the install
echo "# changed on the server" >> "$B/backup.sh"
bash "$here/install.sh" --dry > "$tmp/dry.log" 2>&1
is "install.sh --dry names what would change" grep -q 'would replace .*backup.sh' "$tmp/dry.log"
is "... and changes nothing" grep -q 'changed on the server' "$B/backup.sh"
bash "$here/install.sh" > "$tmp/again.log" 2>&1
is "install.sh replaces a changed script" cmp "$here/backup.sh" "$B/backup.sh"
is "... and keeps the one it replaced" grep -q 'changed on the server' "$B"/replaced/*/backup.sh
is "... and leaves the conf file and the passphrase alone" test "$(cat "$B/pass")" = "a test passphrase, not a real one"

# Nothing private belongs in these files: no address, token or passphrase.
isnt "no web address or token value in the scripts" grep -E -n 'script\.google|https://[a-z]|TOKEN=[^$" ,)]|URL=[^$" ,)]' "$here"/*.sh "$here"/*.service "$here"/*.timer --exclude=server_test.sh

[ "$fails" = 0 ] || {
	echo "$fails server script checks failed"
	exit 1
}
echo "server scripts: all checks behave"
