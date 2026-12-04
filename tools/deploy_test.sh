#!/usr/bin/env bash
# Tests for the checks in tools/deploy.sh, with a fake gcloud: nothing here
# touches a server or the network.   bash tools/deploy_test.sh
#
# Each case makes a small repo with deploy.sh in it, a fake "origin", and a
# fake gcloud that answers "which build is live?" and fails the test if the
# script tries to install anything.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null

mkdir "$tmp/bin"
cat >"$tmp/bin/gcloud" <<'FAKE'
#!/usr/bin/env bash
# "compute ssh ... --command 'cat .../VERSION ...'" is the only call the checks make.
echo "$*" >>"$GCLOUD_CALLS"
case "$*" in
*"compute ssh"*VERSION*) echo "snout v0.0.0-1-g$FAKE_LIVE starting" ;;
*) echo "fake gcloud: the script tried to change the server: $*" >&2; exit 99 ;;
esac
FAKE
chmod +x "$tmp/bin/gcloud"
export PATH="$tmp/bin:$PATH"

fails=0
n=0
# new_repo: origin + a clone on main with two commits (first, second), deploy.sh inside.
new_repo() {
	n=$((n + 1))
	repo="$tmp/repo$n"
	git init -q --bare -b main "$tmp/origin$n.git"
	git init -q -b main "$repo"
	mkdir "$repo/tools"
	cp "$here/deploy.sh" "$repo/tools/deploy.sh"
	git -C "$repo" add -A
	git -C "$repo" commit -q -m first
	first="$(git -C "$repo" rev-parse HEAD)"
	git -C "$repo" commit -q --allow-empty -m second
	second="$(git -C "$repo" rev-parse HEAD)"
	git -C "$repo" remote add origin "$tmp/origin$n.git"
	git -C "$repo" push -q origin main
	export GCLOUD_CALLS="$tmp/calls$n"
	: >"$GCLOUD_CALLS"
}
# run <args>: runs the repo's deploy.sh; sets $code and $out.
run() {
	code=0
	out="$(bash "$repo/tools/deploy.sh" "$@" 2>&1)" || code=$?
}
# expect <name> <exit code> <text in the output> <gcloud calls>
expect() {
	local calls
	calls="$(wc -l <"$GCLOUD_CALLS" | tr -d ' ')"
	if [ "$code" = "$2" ] && printf '%s' "$out" | grep -q -- "$3" && [ "$calls" = "$4" ]; then
		echo "ok   $1"
	else
		echo "FAIL $1: exit $code (want $2), $calls gcloud calls (want $4), output:"
		printf '%s\n' "$out" | sed 's/^/     /'
		fails=$((fails + 1))
	fi
}

# 1. The live build already is this commit: nothing installed, no restart.
new_repo
FAKE_LIVE="${second:0:7}" run
expect "already live: no install, no restart" 0 "already live" 1

# 2. The same, noted on the run's summary page.
new_repo
GITHUB_STEP_SUMMARY="$tmp/summary" FAKE_LIVE="${second:0:7}" run
expect "already live, with a summary" 0 "already live" 1
grep -q "already live" "$tmp/summary" || { echo "FAIL the summary has no line"; fails=$((fails + 1)); }

# 3. main moved on while this run waited: exit 75, said clearly, server not asked.
new_repo
git clone -q "$tmp/origin$n.git" "$tmp/other$n"
git -C "$tmp/other$n" commit -q --allow-empty -m third
git -C "$tmp/other$n" push -q origin main
FAKE_LIVE="${first:0:7}" run
expect "main moved on: exit 75, nothing deployed" 75 "NOTHING DEPLOYED BY THIS RUN: main moved on" 0

# 4. A commit that is not pushed: refused as before.
new_repo
git -C "$repo" commit -q --allow-empty -m unpushed
FAKE_LIVE="${first:0:7}" run
expect "unpushed commit refused" 1 "HEAD is not origin/main" 0

# 5. Uncommitted files: refused as before.
new_repo
echo x >"$repo/stray.go"
FAKE_LIVE="${first:0:7}" run
expect "dirty tree refused" 1 "uncommitted or untracked" 0

# 6. The live build is a commit nobody pushed: refused as before.
new_repo
FAKE_LIVE=0123abc run --check
expect "live build never pushed: refused" 1 "never pushed" 1

# 7. The live build is in main's history but not part of this branch's: refused as before.
new_repo
git -C "$repo" checkout -q --orphan side
git -C "$repo" commit -q -m side
side="$(git -C "$repo" rev-parse HEAD)"
git -C "$repo" checkout -q main
FAKE_LIVE="${side:0:7}" run --check
expect "live build outside main's history: refused" 1 "not part of main's history" 1

# 8. An older build is live: the checks pass, and --check installs nothing.
new_repo
FAKE_LIVE="${first:0:7}" run --check
expect "older build live: checks pass" 0 "checks passed" 1

# 9. --check on a build that is already live says so too.
new_repo
FAKE_LIVE="${second:0:7}" run --check
expect "already live under --check" 0 "already live" 1

# 10. On the server the new build must load the live data before anything is
# installed or restarted, and a failure must stop the script there.
steps="$(grep -n -e 'snout-new --check-data .* || { .*exit 1; }' -e 'linkcheck.py save' -e 'install -m 755 ~/snout-new' -e 'systemctl restart badger-scan' "$here/deploy.sh" | cut -d: -f1 | tr '\n' ' ')"
set -- $steps
if [ $# -ge 4 ] && grep -n 'snout-new --check-data' "$here/deploy.sh" | grep -q "^$1:" && [ "$1" -lt "$2" ] && [ "$1" -lt "$3" ] && [ "$1" -lt "$4" ]; then
	echo "ok   the live data is loaded by the new build before the install and the restart"
else
	echo "FAIL the --check-data step is missing from deploy.sh or comes after the install (lines: $steps)"
	fails=$((fails + 1))
fi

[ "$fails" = 0 ] || { echo "$fails deploy.sh checks failed"; exit 1; }
echo "deploy.sh: all checks behave"
