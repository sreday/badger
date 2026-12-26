# Snuffle

The voice remote: the Badger logo as a talking 3D face, and one button.

`face/` holds the face. `trace.py` turns the logo into vector shapes (`logo.json`), `head.js` lifts them onto the form of a head, `page.html` is the screen, `build.py` puts everything into one page. three.js is MIT licensed.

- Facing forward it is the logo. Shapes never touch when it turns. No fur, gloss, pupils or tongue.
- Hold the button to talk, let go to send (or tap, talk, tap), tap to stop it talking. One voice, the man's (Marek, December 26 2026). While it listens the button shows a waveform of the real microphone: flat means it hears nothing.
- The two sound files are a made-up sample sentence.

## The lock (`/snuffle/`)

Three users: Ultra, SREday, Filmforum. Badger's shared admin password opens nothing here.

1. `tools/snuffle-code.sh ultra` makes a set-up code on the owner's computer and puts it on the clipboard. The server only gets its hash. Good once, for a day.
2. On the phone: add `/snuffle/` to the Home Screen, open it from there (iOS keeps the two apart) and enter the code.
3. Turn on Face ID or Touch ID (a passkey; the phone may offer its own passcode instead). From then on that opens it. There is no PIN and no voice check.

- Face ID can be tried as often as needed: nothing here locks anybody out.
- Asked again after five minutes away, after half a day at most, and after a server restart. Adding or removing a phone needs a check made in the last two minutes; so does a yes to a job that sends or changes real data (`just()`).
- Another phone: an Ultra phone makes a code for it (Phones, Add a phone), good once, for ten minutes. A stranger has nothing to ask or to ring. All phones lost: a new code from the computer.
- Stored in `DATA_DIR/snuffle/auth.json`: cookies and codes as hashes, passkeys as public keys. `store` is an interface, ready to move to a database.

## The voice (`voice.go`, `app/voice.js`)

As little waiting as possible. Each phrase comes from the first place that has it:

1. **The base:** `voice/phrases.json`, 36 phrases, on the phone after opening. More: add a list, make one long take per voice with pauses of over a second, `voice/cut.py <folder>`.
2. **Kept:** every new phrase is saved on the phone (the last 600) and costs nothing the next time. Whole short phrases, not words: glued words sound chopped.
3. **New:** the phone talks to ElevenLabs directly and plays while the rest is still being made. The server only hands an open phone a one-time pass, so the words never reach it and the key never leaves it. `warm()` opens the line early, for when the button goes down.

The whole answer is read out (`say`, then `show`), one answer after the other; a tap stops it. `quiet` is on the screen only: names and contact details go there, and `spoken()` keeps mail addresses and phone numbers out in any case. Without a key the base still speaks and new phrases stay silent. The key: copy it, then `tools/snuffle-voice-key.sh` (clipboard to server, never printed, no restart). `SNUFFLE_VOICE_URL` points tests elsewhere.

## Talking (`talk.go`, `app/talk.js`)

Everything runs in the cloud; no computer has to be awake.

1. **Words:** the phone streams the microphone to ElevenLabs with a one-time pass and gets text back. Recording starts with the press; what is said before the line is open is sent when it opens.
2. **Ask:** the phone locks the text for the user's phones and their Claude session (`app/box.js`) and leaves it here. The server passes on what it cannot read.
3. **Work:** the ask goes to the session that is already listening, or starts one: a scheduled task in that user's own Claude account, called with a one-time ticket. The ticket opens that talk only, for twelve hours at most.
4. **Answer:** `say` is spoken, `show` is on the screen. All the user's phones get it.

- A question with "Go ahead" and "No": the yes needs Face ID from the last two minutes, and the server checks it, not the page.
- A session that is busy when something new is asked: after three minutes another one starts. After nine minutes with nobody taking it, the phone says so. At most 25 starts an hour for each user.
- Kept: the last 200 lines, 30 days at most (`talks.json`, locked). A phone reads only what was said after it came.
- The session's own side (the program and what it is told) lives with the owner, not here.
- Linking a user: `tools/snuffle-cloud.sh key ultra`, put the copied line into the cloud environment, make the task with an API trigger, copy its token, `tools/snuffle-cloud.sh task ultra <address>`. `SNUFFLE_CLOUD_URL` points tests elsewhere.
