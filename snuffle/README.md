# Snuffle

The voice remote: the Badger logo as a talking 3D face, and one button.

`face/` holds the face. `trace.py` turns the logo into vector shapes (`logo.json`), `head.js` lifts them onto the form of a head, `page.html` is the screen, `build.py` puts everything into one page. three.js is MIT licensed.

- Facing forward it is the logo. Shapes never touch when it turns. No fur, gloss, pupils or tongue.
- Hold the button to talk, let go to send, tap to stop it talking. The voice can be switched in the middle of a sentence.
- The two sound files are a made-up sample sentence.

## The lock (`/snuffle/`)

Three users: Ultra, SREday, Filmforum. Badger's shared admin password opens nothing here.

1. `tools/snuffle-code.sh ultra` makes a set-up code on the owner's computer and puts it on the clipboard. The server only gets its hash. Good once, for a day.
2. On the phone: add `/snuffle/` to the Home Screen, open it from there (iOS keeps the two apart) and enter the code.
3. Turn on Face ID or Touch ID (a passkey; the phone may offer its own passcode instead). From then on that opens it. There is no PIN and no voice check.

- Face ID can be tried as often as needed: nothing here locks anybody out.
- Asked again after five minutes away, after half a day at most, and after a server restart. Adding or removing a phone needs a check made in the last two minutes; jobs that send or change real data will use the same `just()`.
- Another phone: an Ultra phone makes a code for it (Phones, Add a phone), good once, for ten minutes. A stranger has nothing to ask or to ring. All phones lost: a new code from the computer.
- Stored in `DATA_DIR/snuffle/auth.json`: cookies and codes as hashes, passkeys as public keys. `store` is an interface, ready to move to a database.

## The voice (`voice.go`, `app/voice.js`)

As little waiting as possible. Each phrase comes from the first place that has it:

1. **The base:** `voice/phrases.json`, 36 phrases in both voices, on the phone after opening. More: add a list, make one long take per voice with pauses of over a second, `voice/cut.py <folder>`.
2. **Kept:** every new phrase is saved on the phone (the last 600) and costs nothing the next time. Whole short phrases, not words: glued words sound chopped.
3. **New:** the phone talks to ElevenLabs directly and plays while the rest is still being made. The server only hands an open phone a one-time pass, so the words never reach it and the key never leaves it. `warm()` opens the line early, for when the button goes down.

`say()` gets no names or contact details; whoever calls it leaves them for the screen. Without a key the base still speaks and new phrases stay silent. The key: copy it, then `tools/snuffle-voice-key.sh` (clipboard to server, never printed, no restart). `SNUFFLE_VOICE_URL` points tests elsewhere.
