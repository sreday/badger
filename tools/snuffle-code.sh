#!/usr/bin/env bash
# A set-up code for Snuffle: lets one phone in as that user.
#
#   tools/snuffle-code.sh ultra|sreday|filmforum
#
# The code is made here and goes to this computer's clipboard, nowhere else:
# it is never printed, and the server gets its hash only. Good once, for a
# day; making a new one ends the one before.
set -euo pipefail

VM="${SNOUT_VM:-badger-scan}"
ZONE="${SNOUT_ZONE:-us-central1-a}"
PROJECT="${SNOUT_PROJECT:-sreday-badger-scan}"
DIR="${SNUFFLE_DIR:-/opt/badger-scan/data/snuffle}"

case "$(printf %s "${1:-}" | tr '[:upper:]' '[:lower:]')" in
ultra) user=Ultra ;;
sreday) user=SREday ;;
filmforum) user=Filmforum ;;
*) echo "usage: tools/snuffle-code.sh ultra|sreday|filmforum" >&2; exit 2 ;;
esac

if command -v pbcopy >/dev/null; then clip=pbcopy
elif command -v clip.exe >/dev/null; then clip=clip.exe
else echo "no clipboard here: nothing made" >&2; exit 1; fi

IFS=' ' read -r code hash expires <<<"$(python3 - <<'PY'
import datetime, hashlib, secrets
code = "".join(secrets.choice("ABCDEFGHJKMNPQRSTUVWXYZ23456789") for _ in range(20))
end = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(days=1)
print("-".join(code[i:i + 4] for i in range(0, 20, 4)), hashlib.sha256(code.encode()).hexdigest(), end.strftime("%Y-%m-%dT%H:%M:%SZ"))
PY
)"
put="test -d $DIR && umask 077 && cat >$DIR/.setup.tmp && chown --reference=$DIR $DIR/.setup.tmp && mv $DIR/.setup.tmp $DIR/setup-$user.json"
printf '{"hash":"%s","expires":"%s"}\n' "$hash" "$expires" |
	gcloud compute ssh "$VM" --zone "$ZONE" --project "$PROJECT" --quiet --command "sudo sh -c '$put'"
printf %s "$code" | $clip
echo "The $user set-up code is on the clipboard. Good once, until $expires."
