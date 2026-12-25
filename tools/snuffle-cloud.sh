#!/usr/bin/env bash
# Links a Snuffle user to the scheduled task in their own Claude account that
# does what is asked. Nothing secret is printed.
#
#   tools/snuffle-cloud.sh key  ultra|sreday|filmforum
#       makes the key pair. The private half goes to the clipboard as a
#       SNUFFLE_KEY=... line for the cloud environment, nowhere else; the
#       server gets the public half. Doing it again replaces both.
#   tools/snuffle-cloud.sh task ultra|sreday|filmforum <the task's fire address>
#       takes the task's token from the clipboard to the server.
set -euo pipefail

VM="${SNOUT_VM:-badger-scan}"
ZONE="${SNOUT_ZONE:-us-central1-a}"
PROJECT="${SNOUT_PROJECT:-sreday-badger-scan}"
DIR="${SNUFFLE_DIR:-/opt/badger-scan/data/snuffle}"
usage() { sed -n '5,10p' "$0" | sed 's/^# *//' >&2; exit 2; }

case "$(printf %s "${2:-}" | tr '[:upper:]' '[:lower:]')" in
ultra) user=Ultra ;;
sreday) user=SREday ;;
filmforum) user=Filmforum ;;
*) usage ;;
esac
if command -v pbcopy >/dev/null; then clip() { pbcopy; }; paste() { pbpaste; }
elif command -v clip.exe >/dev/null; then clip() { clip.exe; }; paste() { powershell.exe -NoProfile -Command Get-Clipboard; }
else echo "no clipboard here: nothing done" >&2; exit 1; fi

# put merges {"name":"value"} from its input into the user's file on the server
put() {
	gcloud compute ssh "$VM" --zone "$ZONE" --project "$PROJECT" --quiet --command "sudo python3 -c '
import json,os,sys
d,f=\"$DIR\",\"$DIR/cloud-$user.json\"
o=json.load(open(f)) if os.path.exists(f) else {}
o.update(json.load(sys.stdin))
t=d+\"/.cloud.tmp\"
h=os.open(t,os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
os.write(h,json.dumps(o).encode());os.close(h)
s=os.stat(d);os.chown(t,s.st_uid,s.st_gid);os.replace(t,f)'"
}

case "$1" in
key)
	pem="$(openssl ecparam -name prime256v1 -genkey -noout)"
	private="$(printf '%s\n' "$pem" | openssl pkcs8 -topk8 -nocrypt -outform DER | base64 | tr -d '\r\n')"
	public="$(printf '%s\n' "$pem" | openssl ec -pubout -outform DER 2>/dev/null | tail -c 65 | base64 | tr -d '\r\n')"
	printf '{"key":"%s"}' "$public" | put
	printf 'SNUFFLE_KEY=%s' "$private" | clip
	echo "The $user key is made. Its line for the cloud environment is on the clipboard."
	;;
task)
	url="$(printf %s "${3:-}" | tr -d '[:space:]')"
	[[ "$url" =~ ^https://api\.anthropic\.com/v1/claude_code/routines/[A-Za-z0-9_-]+/fire$ ]] || { echo "The address should look like https://api.anthropic.com/v1/claude_code/routines/trig_.../fire" >&2; exit 1; }
	token="$(paste | tr -d '[:space:]')"
	[[ "$token" =~ ^sk-ant-oat[A-Za-z0-9_-]+$ ]] || { echo "The clipboard does not hold the task's token (they start with sk-ant-oat)." >&2; exit 1; }
	printf '{"url":"%s","token":"%s"}' "$url" "$token" | put
	printf '' | clip
	echo "$user is linked. The clipboard was emptied."
	;;
*) usage ;;
esac
