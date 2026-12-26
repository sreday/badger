#!/usr/bin/env bash
# Takes the ElevenLabs key from this computer's clipboard and puts it on the
# server for Snuffle's voice. The key is never printed. No restart needed.
#
#   copy the key, then: tools/snuffle-voice-key.sh
set -euo pipefail

VM="${SNOUT_VM:-badger-scan}"
ZONE="${SNOUT_ZONE:-us-central1-a}"
PROJECT="${SNOUT_PROJECT:-sreday-badger-scan}"
DIR="${SNUFFLE_DIR:-/opt/badger-scan/data/snuffle}"

if command -v pbpaste >/dev/null; then key="$(pbpaste)"
else key="$(powershell.exe -NoProfile -Command Get-Clipboard)"; fi
key="$(printf %s "$key" | tr -d '[:space:]')"
case "$key" in
sk_*) ;;
*) echo "The clipboard does not hold an ElevenLabs key (they start with sk_)." >&2; exit 1 ;;
esac

for need in "tts_websocket:Text to Speech" "realtime_scribe:Speech to Text"; do
	code="$(printf 'header = "xi-api-key: %s"\n' "$key" | curl -s -o /dev/null -w '%{http_code}' -K - -X POST --data '' "https://api.elevenlabs.io/v1/single-use-token/${need%%:*}")"
	[ "$code" = 200 ] || { echo "ElevenLabs refused the key ($code). It needs access to ${need#*:}. Nothing was changed." >&2; exit 1; }
done

put="test -d $DIR && umask 077 && cat >$DIR/.voice.tmp && chown --reference=$DIR $DIR/.voice.tmp && mv $DIR/.voice.tmp $DIR/voice.key"
printf '%s\n' "$key" | gcloud compute ssh "$VM" --zone "$ZONE" --project "$PROJECT" --quiet --command "sudo sh -c '$put'"
if command -v pbcopy >/dev/null; then printf '' | pbcopy; else printf '' | clip.exe; fi
echo "The voice key works and is on the server. The clipboard was emptied."
