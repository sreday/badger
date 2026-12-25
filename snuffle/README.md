# Snuffle

The voice remote: the Badger logo as a talking 3D face, and one button.

`face/` holds the face. `trace.py` turns the logo into vector shapes (`logo.json`), `head.js` lifts them onto the form of a head, `page.html` is the screen, `build.py` puts everything into one page. three.js is MIT licensed.

- Facing forward it is the logo. Shapes never touch when it turns. No fur, gloss, pupils or tongue.
- Hold the button to talk, let go to send, tap to stop it talking. The voice can be switched in the middle of a sentence.
- The two sound files are a made-up sample sentence.
