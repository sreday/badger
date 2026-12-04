#!/bin/sh
# Refuses a push to main when the commit being pushed does not build, vet
# and pass its tests. On 2026-12-01 and 12-02 two such commits reached main
# (one was a partial commit: the folder built, the commit did not), so the
# check runs on the commit itself, in a throwaway worktree, never on the
# working folder. About half a minute per push.
#
# Plain sh: the Mac, Linux and Git for Windows (which runs hooks with its
# own sh) all use this one file. It is not installed by the repo; each
# clone switches it on once:
#
#   no pre-push hook yet (the Windows PC, a fresh clone):
#     printf '#!/bin/sh\nexec sh "$(git rev-parse --show-toplevel)/tools/pre-push.sh" "$@"\n' >.git/hooks/pre-push
#     chmod +x .git/hooks/pre-push
#
#   a local pre-push hook exists and must keep running first (the Mac):
#     replace its last line "exit 0" with
#     exec sh "$(git rev-parse --show-toplevel)/tools/pre-push.sh" --main "$@"
#     (--main: the first hook has read git's list of what is pushed, so this
#     one checks the local main branch whenever it is ahead of the remote's)
#
# By hand:  tools/pre-push.sh --commit <sha>   check one commit
#
# No Go on the machine: says so and lets the push through; GitHub still
# tests every push before it deploys.
set -u

say() { echo "pre-push: $*" >&2; }

mode=stdin
commit=""
remote=origin
case "${1:-}" in
--commit) mode=commit; commit="${2:-}" ;;
--main) mode=main; remote="${2:-origin}" ;;
*) remote="${1:-origin}" ;;
esac

zero=0000000000000000000000000000000000000000
shas=""
case "$mode" in
commit)
	shas="$(git rev-parse --verify -q "$commit^{commit}")" || { say "no such commit: $commit"; exit 2; }
	;;
main)
	sha="$(git rev-parse --verify -q refs/heads/main)" || exit 0
	[ "$sha" = "$(git rev-parse --verify -q "refs/remotes/$remote/main")" ] || shas="$sha"
	;;
stdin)
	# git's list: <local ref> <local sha> <remote ref> <remote sha>, one line per ref pushed.
	while read -r local_ref local_sha remote_ref remote_sha; do
		[ "$remote_ref" = refs/heads/main ] || continue
		[ "$local_sha" = "$zero" ] && continue
		shas="$shas $local_sha"
	done
	;;
esac
[ -n "$shas" ] || exit 0 # nothing goes to main

# Go: on PATH, or where the installers put it.
if ! command -v go >/dev/null 2>&1; then
	for d in /usr/local/go/bin "/c/Program Files/Go/bin" "$HOME/go/bin" /opt/homebrew/bin; do
		if [ -x "$d/go" ] || [ -x "$d/go.exe" ]; then
			PATH="$PATH:$d"
			break
		fi
	done
fi
if ! command -v go >/dev/null 2>&1; then
	say "SKIPPED: Go was not found on this machine, so the build was not checked here. GitHub tests it after the push."
	exit 0
fi

gitdir="$(git rev-parse --git-common-dir)"
passed="$gitdir/badger-pre-push-passed" # the last commit that passed: a repeated push is not checked twice
tmp=""
cleanup() {
	[ -n "$tmp" ] || return 0
	git worktree remove --force "$tmp/src" >/dev/null 2>&1
	rm -rf "$tmp"
	git worktree prune >/dev/null 2>&1
}
trap cleanup EXIT
trap 'exit 1' INT TERM

for sha in $shas; do
	short="$(git rev-parse --short "$sha")"
	if [ "$(cat "$passed" 2>/dev/null)" = "$sha" ]; then
		say "$short already passed build, vet and tests here"
		continue
	fi
	tmp="$(mktemp -d)" || { say "REFUSED: no temporary folder for the check"; exit 1; }
	if ! git worktree add -q --detach "$tmp/src" "$sha" >/dev/null 2>&1; then
		say "REFUSED: could not check out $short for the check"
		exit 1
	fi
	say "checking commit $short (build, vet, tests) before it goes to main..."
	start="$(date +%s)"
	for step in "build ./..." "vet ./..." "test ./..."; do
		# shellcheck disable=SC2086
		if ! out="$(cd "$tmp/src" && go $step 2>&1)"; then
			printf '%s\n' "$out" | tail -40 >&2
			say "REFUSED: commit $short fails 'go $step'. Nothing was pushed."
			say "The check ran on the commit, not on your folder: a file that is edited but not committed is a likely cause."
			exit 1
		fi
	done
	say "commit $short builds and passes its tests ($(($(date +%s) - start)) s)"
	printf '%s\n' "$sha" >"$passed"
	cleanup
	tmp=""
done
exit 0
