"""Where the face is in a lineup card's cut-outs, for the Conf42 framing.

Conf42 headshots run from the top of the hair to just under the chin. The
site's own tool (conf42.com/headshots) finds the chin with MediaPipe's face
model; Snort's server has none, so the cut-out run looks, after the cutting,
and sends Snort two numbers per picture: the face's middle and the chin, as
shares of the picture. The pictures stay on this machine and go with it.
Prints counts only. Without an answer Snort frames by the eyes.
"""
import json
import os
import sys
import urllib.request

import mediapipe as mp
import numpy as np
from PIL import Image

MODEL = "https://storage.googleapis.com/mediapipe-models/face_landmarker/face_landmarker/float16/1/face_landmarker.task"


def finder(path):
    if not os.path.exists(path):
        urllib.request.urlretrieve(MODEL, path)
    v = mp.tasks.vision
    return v.FaceLandmarker.create_from_options(v.FaceLandmarkerOptions(
        base_options=mp.tasks.BaseOptions(model_asset_path=path), num_faces=3))


def face(img, fl):
    """{x, chin} of the biggest face on mid grey, or None (as the site's tool does)."""
    img = img.convert("RGBA")
    img.thumbnail((1024, 1024), Image.LANCZOS)
    on = Image.new("RGBA", img.size, (128, 128, 128, 255))
    on.alpha_composite(img)
    res = fl.detect(mp.Image(image_format=mp.ImageFormat.SRGB, data=np.ascontiguousarray(on.convert("RGB"))))
    best = max(res.face_landmarks, key=lambda m: abs(m[454].x - m[234].x), default=None)
    if best is None:
        return None
    return {"x": round((best[234].x + best[454].x) / 2, 4), "chin": round(best[152].y, 4)}


def main():
    base = os.environ.get("SNORT_URL", "https://scan.sreday.com/snort").rstrip("/")
    job, folder = os.environ["JOB"], os.environ["CUTS_DIR"]
    if not job or "/" in job or ".." in job:
        sys.exit("bad job")
    fl = finder(os.path.join(folder, "face.task"))
    found = {}
    for name in sorted(os.listdir(folder)):
        if name.endswith(".png"):
            f = face(Image.open(os.path.join(folder, name)), fl)
            if f:
                found[name[:-4]] = f
    print(f"faces found: {len(found)}", flush=True)
    if found:
        req = urllib.request.Request(f"{base}/api/cutouts/{job}/faces", data=json.dumps(found).encode(), method="POST", headers={
            "Authorization": "Bearer " + os.environ["SNORT_CUTOUT_KEY"], "User-Agent": "snort-cutout", "Content-Type": "application/json"})
        urllib.request.urlopen(req, timeout=60).read()


if __name__ == "__main__":
    main()
