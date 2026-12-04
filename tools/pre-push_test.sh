#!/usr/bin/env bash
# Tests for tools/pre-push.sh on a tiny Go module in a temporary repo.
#   bash tools/pre-push_test.sh        (needs Go; no network)
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
export PATH="$PATH:/usr/local/go/bin"
command -v go >/dev/null 2>&1 || { echo "pre-push test skipped: no Go here"; exit 0; }
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GOFLAGS=-mod=mod GOPROXY=off

repo="$tmp/repo"
git init -q -b main "$repo"
cd "$repo"
printf 'module example.com/t\n\ngo 1.21\n' >go.mod
printf 'package t\n\nfunc Two() int { return 2 }\n' >t.go
printf 'package t\n\nimport "testing"\n\nfunc TestTwo(t *testing.T) {\n\tif Two() != 2 {\n\t\tt.Fatal("not 2")\n\t}\n}\n' >t_test.go
git add -A && git commit -q -m good
good="$(git rev-parse HEAD)"
zero=0000000000000000000000000000000000000000

fails=0
# expect <name> <exit code> <text> : uses $code and $out
expect() {
	if [ "$code" = "$2" ] && { [ -z "$3" ] || printf '%s' "$out" | grep -q -- "$3"; }; then
		echo "ok   $1"
	else
		echo "FAIL $1: exit $code (want $2), output:"
		printf '%s\n' "$out" | sed 's/^/     /'
		fails=$((fails + 1))
	fi
}
# hook <stdin line> [args]: runs the script the way git does.
hook() {
	local line="$1"
	shift
	code=0
	out="$(printf '%s' "$line" | sh "$here/pre-push.sh" "$@" 2>&1)" || code=$?
}

hook "refs/heads/main $good refs/heads/main $zero
" origin url
expect "a good commit goes through" 0 "builds and passes its tests"

hook "refs/heads/main $good refs/heads/main $zero
" origin url
expect "the same commit again is not checked twice" 0 "already passed"

# A partial commit: the folder builds, the commit does not (6dbb651 on 2026-12-01).
printf 'package t\n\nfunc Two() int { return helper() }\n' >t.go
printf 'package t\n\nfunc helper() int { return 2 }\n' >helper.go
git add t.go && git commit -q -m partial # helper.go stays uncommitted
partial="$(git rev-parse HEAD)"
go build ./... # the folder itself is fine
hook "refs/heads/main $partial refs/heads/main $good
" origin url
expect "a partial commit is refused" 1 "REFUSED: commit .* fails 'go build"

git add helper.go && git commit -q -m rest
# A test that never passed (153f455 on 2026-12-02).
printf 'package t\n\nimport "testing"\n\nfunc TestTwo(t *testing.T) {\n\tif Two() != 3 {\n\t\tt.Fatal("not 3")\n\t}\n}\n' >t_test.go
git add -A && git commit -q -m badtest
bad="$(git rev-parse HEAD)"
hook "refs/heads/main $bad refs/heads/main $good
" origin url
expect "a failing test is refused" 1 "REFUSED: commit .* fails 'go test"

hook "refs/heads/side $bad refs/heads/side $zero
" origin url
expect "another branch is not checked" 0 ""
[ -z "$out" ] || { echo "FAIL another branch printed something"; fails=$((fails + 1)); }

hook "(delete) $zero refs/heads/main $good
" origin url
expect "deleting is not checked" 0 ""

# --main: the first hook used git's list up; local main is checked when it is ahead of the remote's.
git update-ref refs/remotes/origin/main "$good"
hook "" --main origin url
expect "--main checks local main when it is ahead" 1 "REFUSED"
git update-ref refs/remotes/origin/main "$bad"
hook "" --main origin url
expect "--main: nothing to push, nothing checked" 0 ""

hook "" --commit "$good"
expect "--commit checks one commit" 0 "already passed\|builds and passes"

# No Go on the machine: a clear line, and the push goes through.
sed 's#for d in .*; do#for d in /nonexistent; do#' "$here/pre-push.sh" >"$tmp/nogo.sh"
gitdir="$(dirname "$(command -v git)")"
code=0
out="$(printf 'refs/heads/main %s refs/heads/main %s\n' "$bad" "$good" | PATH="$gitdir:/usr/bin:/bin" sh "$tmp/nogo.sh" origin url 2>&1)" || code=$?
if [ -x "$gitdir/go" ] || [ -x /usr/bin/go ] || [ -x /bin/go ]; then
	echo "ok   (no-Go case not testable here: Go sits in a system folder)"
else
	expect "no Go: skipped with a clear line" 0 "SKIPPED: Go was not found"
fi

left="$(git worktree list | wc -l | tr -d ' ')"
[ "$left" = 1 ] || { echo "FAIL $((left - 1)) throwaway worktrees left behind"; fails=$((fails + 1)); }

[ "$fails" = 0 ] || { echo "$fails pre-push checks failed"; exit 1; }
echo "pre-push.sh: all checks behave"
