#!/usr/bin/env bash
# Deploy Snout (and the tools it hosts) to scan.sreday.com.
#
# GitHub runs this on every push to main (.github/workflows/deploy.yml);
# by hand it is the fallback. It refuses to ship anything that could take a
# feature off the live site:
#   1. the working tree must be clean (nothing uncommitted, no stray .go/.html),
#   2. HEAD must be origin/main, pushed (what is live is always on GitHub),
#   3. the build that is live now must be part of HEAD's history. If it is
#      not, another machine deployed work it never pushed: installing this
#      build would silently remove that work. Push it from that machine,
#      pull here, deploy again.
#
# On the server, before anything is installed, the new build loads the live
# data without starting (snout --check-data: every tool's store, read only).
# A build that cannot load it is not installed and nothing is restarted.
#
# It also leaves the server alone when there is nothing to do:
#   - the live build already is this commit: no install, no restart
#     (a second run for the same commit used to restart the service);
#   - main moved on while this run waited: the newer push's run deploys
#     everything, this one says so and ends with exit code 75.
#
# Usage: tools/deploy.sh            deploy origin/main
#        tools/deploy.sh --check    run the checks, deploy nothing
#        tools/deploy.sh --again    install and restart although this commit
#                                   is already live (after a change to the
#                                   server's settings)
#        tools/deploy.sh --replace <sha>
#                                   deploy although live build <sha> is not in
#                                   this history (only after checking by hand
#                                   that nothing in it is missing from main)
set -euo pipefail

VM="${SNOUT_VM:-badger-scan}"
ZONE="${SNOUT_ZONE:-us-central1-a}"
PROJECT="${SNOUT_PROJECT:-sreday-badger-scan}"
DIR=/opt/badger-scan

check_only=0
again=0
replace=""
MOVED_ON=75 # exit code: nothing deployed because main has newer commits (deploy.yml shows it as a note, not a failure)
while [ $# -gt 0 ]; do
	case "$1" in
	--check) check_only=1 ;;
	--again) again=1 ;;
	--replace) replace="${2:?--replace needs the sha of the live build}"; shift ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
	shift
done

stop() { echo "NOT DEPLOYED: $*" >&2; exit 1; }
# One line for the run's summary page on GitHub (nothing by hand).
note() { [ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$*" >>"$GITHUB_STEP_SUMMARY"; }
# SNOUT_SSH_FLAGS: extra gcloud flags for ssh and scp (GitHub sets a short-lived key and no questions).
remote() { gcloud compute ssh "$VM" --zone "$ZONE" --project "$PROJECT" ${SNOUT_SSH_FLAGS:-} --command "$1"; }

cd "$(git -C "$(dirname "$0")" rev-parse --show-toplevel)"
export PATH="$PATH:/usr/local/go/bin"

# 1. Clean tree.
[ "$(git rev-parse --abbrev-ref HEAD)" = main ] || stop "not on main."
dirty="$(git status --porcelain)"
[ -z "$dirty" ] || stop "uncommitted or untracked files. Commit and push them first:
$dirty"

# 2. Pushed.
git fetch -q origin main
head="$(git rev-parse HEAD)"
main="$(git rev-parse origin/main)"
if [ "$head" != "$main" ] && git merge-base --is-ancestor "$head" "$main"; then
	msg="NOTHING DEPLOYED BY THIS RUN: main moved on from $(git rev-parse --short "$head") to $(git rev-parse --short "$main"). The run for that newer push deploys both; check that one."
	echo "$msg" >&2
	note "$msg"
	exit $MOVED_ON
fi
[ "$head" = "$main" ] ||
	stop "HEAD is not origin/main. Pull (git pull --rebase) and push first."

# 3. The live build is in this history.
live="$(remote "cat $DIR/VERSION 2>/dev/null || sudo journalctl -u badger-scan -n 2000 --no-pager | grep -o 'snout v[^ ]* starting' | tail -1" | tr -d '\r' | tail -1)"
live_sha="$(printf '%s' "$live" | grep -oE 'g[0-9a-f]{7,40}' | tail -1 | cut -c2- || true)"
case "$live" in *-dirty*) live_dirty=1 ;; *) live_dirty=0 ;; esac
echo "live now: ${live:-unknown}"
if [ -n "$live_sha" ] && [ "$live_dirty" = 0 ] && [ -z "$replace" ] && [[ "$head" == "$live_sha"* ]]; then
	if [ "$again" = 0 ]; then
		msg="already live: the running build is this commit ($(git rev-parse --short "$head")). Nothing installed, no restart."
		echo "$msg"
		note "$msg"
		exit 0
	fi
	echo "already live, installing and restarting again as asked (--again)"
fi
if [ -z "$live_sha" ]; then
	[ -n "$replace" ] || stop "can't tell which build is live. Find out, then --replace <sha>."
elif [ -n "$replace" ] && [[ "$live_sha" == "$replace"* || "$replace" == "$live_sha"* ]]; then
	echo "replacing $live_sha as asked (--replace)"
elif [ "$live_dirty" = 1 ]; then
	stop "the live build ($live) was made from uncommitted files on some machine.
Commit and push that work there, pull here, then deploy."
elif ! git cat-file -e "$live_sha^{commit}" 2>/dev/null; then
	stop "the live build ($live_sha) is a commit that was never pushed: another
machine deployed it. Deploying now would remove that work from the site.
Push it from that machine, pull here, then deploy."
elif ! git merge-base --is-ancestor "$live_sha" "$head"; then
	stop "the live build ($live_sha) is not part of main's history.
Deploying now could remove what it has. Merge it into main first."
fi

version="$(git describe --tags --always)"
echo "checks passed: $version can replace the live build"
[ "$check_only" = 0 ] || exit 0

# Build and install.
out="$(mktemp -d)/snout"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-X main.version=$version" -o "$out" ./snout
sum="$(shasum -a 256 "$out" 2>/dev/null || sha256sum "$out")"
sum="${sum%% *}"
gcloud compute scp "$out" "$VM:snout-new" --zone "$ZONE" --project "$PROJECT" ${SNOUT_SSH_FLAGS:-}
gcloud compute scp tools/linkcheck.py "$VM:linkcheck.py" --zone "$ZONE" --project "$PROJECT" ${SNOUT_SSH_FLAGS:-}
gcloud compute scp tools/host-guard.sh "$VM:host-guard.sh" --zone "$ZONE" --project "$PROJECT" ${SNOUT_SSH_FLAGS:-}
remote "set -e
echo '$sum  snout-new' | sha256sum -c -
chmod +x ~/snout-new
sudo env -i PATH=/usr/bin:/bin ~/snout-new --check-data $DIR/data || { echo 'NOT DEPLOYED: the new build cannot load the live data (see the check-data lines above). Nothing was installed, the running build was not restarted.'; exit 1; }
sudo python3 ~/linkcheck.py save || { echo 'NOT DEPLOYED: the link check could not note what works now (see its line above). Nothing was installed.'; exit 1; }
sudo bash ~/host-guard.sh
if echo '$sum  $DIR/badger-scan' | sha256sum -c - >/dev/null 2>&1; then
	echo 'the same build is installed already: the older build stays the one to go back to'
else
	sudo cp $DIR/badger-scan $DIR/badger-scan.prev
	sudo cp $DIR/VERSION $DIR/VERSION.prev 2>/dev/null || true
fi
sudo install -m 755 ~/snout-new $DIR/badger-scan
echo 'snout $version starting' | sudo tee $DIR/VERSION >/dev/null
sudo systemctl restart badger-scan
sleep 2
if systemctl is-active badger-scan && sudo python3 ~/linkcheck.py verify; then
	echo deployed $version
	exit 0
fi
echo 'NOT DEPLOYED: the new build broke pages that worked. Putting the old build back.'
sudo install -m 755 $DIR/badger-scan.prev $DIR/badger-scan
sudo cp $DIR/VERSION.prev $DIR/VERSION 2>/dev/null || true
sudo systemctl restart badger-scan
sleep 3
systemctl is-active badger-scan
curl -fsS -o /dev/null http://127.0.0.1:8081/robots.txt && echo 'the old build is back and answers'
exit 1"
note "deployed $version"
