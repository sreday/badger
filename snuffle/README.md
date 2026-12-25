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
