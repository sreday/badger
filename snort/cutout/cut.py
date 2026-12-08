"""Snort's cut-out step, run by .github/workflows/cutout.yml.

Seedream makes each headshot on a plain grey studio backdrop. This cuts the
person out with the open-source BiRefNet portrait model (trained on people
and hair) and then cleans the edge against that known backdrop:

  * backdrop-coloured pixels joined to the outside are backdrop, whatever
    alpha the model gave them (grey between strands);
  * edge alpha is re-read from the colour: how far a pixel sits from the
    backdrop towards the nearby hair;
  * the backdrop is taken out of each edge pixel's colour, and the faintest
    edge pixels take the colour of the hair next to them (never the face);
  * loose specks are dropped.

The pictures come from Snort and go straight back to it; nothing is written
to the run's files or logs. This repo is public: print counts only.
"""
import io
import os
import sys
import urllib.error
import urllib.request

import numpy as np
from PIL import Image
from scipy import ndimage as nd


def clean(C, a):
    """C: the creation, HxWx3 in 0..1; a: the model's alpha, HxW. Returns RGBA."""
    seed = a < 0.02
    B = np.median(C[seed], axis=0) if seed.any() else np.array([0.5, 0.5, 0.5], np.float32)
    bgish = np.linalg.norm(C - B, axis=-1) < 0.10
    low = lowcontrast(C, a, B)
    R = outside(bgish & ~low, seed)  # backdrop-coloured, joined to the outside, not see-through
    wide = cloth(R, a)
    if wide.any():  # what was only joined to the outside through the cloth is not backdrop either
        R = outside(bgish & ~low & ~wide, seed)
    Rd = nd.binary_dilation(R | seed, iterations=3)
    solid0 = (a > 0.97) & ~R
    solid = solid0 & (nd.distance_transform_edt(solid0) <= 18)  # the outer ring only: hair or shoulder, never the face
    w = nd.uniform_filter(solid.astype(np.float32), 41)
    H = np.stack([nd.uniform_filter(C[..., k] * solid, 41) for k in range(3)], -1) / np.maximum(w, 1e-3)[..., None]
    num = ((C - B) * (H - B)).sum(-1)
    den = ((H - B) ** 2).sum(-1)
    ac = np.clip(num / np.maximum(den, 1e-4), 0, 1)
    zone = ((a < 0.97) | Rd) & ~seed & ~low
    ok = zone & (w > 0.01) & (den > 0.01)
    an = a.copy()
    an[ok] = np.minimum(a[ok], ac[ok])
    an[zone & ~ok & bgish] = 0
    an[R] = np.minimum(an[R], ac[R] * 0.5)
    lab2, k = nd.label(an > 0.05, structure=np.ones((3, 3)))
    if k:
        sz = nd.sum(np.ones_like(an), lab2, range(1, k + 1))
        big = np.zeros(k + 1, bool)
        big[1:] = sz >= 400
        an[(lab2 > 0) & ~big[lab2]] = 0
    F = C.copy()
    m = an > 0.02
    F[m] = np.clip((C[m] - (1 - an[m, None]) * B) / an[m, None], 0, 1)
    F[~m] = H[~m]
    faint = zone & (an < 0.6) & (w > 0.01)
    F[faint] = H[faint]
    return np.dstack([F, an])


def outside(bgish, seed):
    lab, _ = nd.label(bgish | seed)
    ids = np.unique(lab[seed])
    return np.isin(lab, ids[ids > 0]) & ~seed


def lowcontrast(C, a, B):
    """Where the person's own edge has the backdrop's colour (a grey shirt's
    shaded shoulder on the grey backdrop), colour cannot tell the two apart:
    the model's outline is kept there as it is. Dark hair sits 0.37 and more
    from the backdrop, such cloth under 0.2 (measured 2026-12-08)."""
    sure = a > 0.97
    ring = sure & (nd.distance_transform_edt(sure) <= 18)
    w = nd.uniform_filter(ring.astype(np.float32), 41)
    H = np.stack([nd.uniform_filter(C[..., k] * ring, 41) for k in range(3)], -1) / np.maximum(w, 1e-3)[..., None]
    return (w > 0.01) & (np.linalg.norm(H - B, axis=-1) < 0.25)


def cloth(R, a):
    """Backdrop-coloured areas that are the person after all: a grey shirt on
    the grey backdrop, a black and white photo. The grey left between strands
    of hair is thin; clothes are wide. Where the model is sure of the person
    and the backdrop-coloured area is wider than a gap in hair can be, the
    model is right and the area stays. Without this the clean-up ate holes
    into such shirts from the shoulder inwards (2026-12-07)."""
    T = R & (a >= 0.97)
    r = max(6, round(max(a.shape) * 0.008))  # 19 px on a 2352 px creation: a gap in hair is narrower than twice that
    yy, xx = np.ogrid[-r:r + 1, -r:r + 1]
    return nd.binary_opening(T, structure=xx * xx + yy * yy <= r * r)


def holes(a, an):
    """What share of the person the clean-up took out in wide pieces: the
    check after the fact. Anything wide the model was sure of and the result
    lacks is a hole in the person, whatever made it."""
    sure = a >= 0.97
    r = max(6, round(max(a.shape) * 0.008))
    yy, xx = np.ogrid[-r:r + 1, -r:r + 1]
    gone = nd.binary_opening(sure & (an < 0.5), structure=xx * xx + yy * yy <= r * r)
    return gone, float(gone.sum()) / max(int(sure.sum()), 1)


def mend(C, a, out):
    """Puts back any wide piece of the person the clean-up took out, from the
    creation itself (the pixels are there: nothing is invented). Returns the
    picture and how many pieces were put back."""
    an = out[..., 3]
    gone, share = holes(a, an)
    if not gone.any():
        return out, 0
    back = nd.binary_dilation(gone, iterations=40, mask=(a >= 0.97) & (an < 0.97))
    out = out.copy()
    out[back, :3] = C[back]
    out[back, 3] = a[back]
    return out, int(nd.label(gone)[1])


def cutout(img, session):
    from rembg import remove

    rgb = img.convert("RGB")
    mask = remove(rgb, session=session, only_mask=True)
    C = np.asarray(rgb).astype(np.float32) / 255
    a = np.asarray(mask.convert("L")).astype(np.float32) / 255
    out, mended = mend(C, a, clean(C, a))
    if mended:
        print(f"put back {mended} wide piece(s) of the person the clean-up had taken out", flush=True)
    img = Image.fromarray((out * 255 + 0.5).astype(np.uint8), "RGBA")
    if max(img.size) > 1400:  # the card is 1000 px; Snort's server has 1 GB
        k = 1400 / max(img.size)
        img = img.resize((round(img.width * k), round(img.height * k)), Image.LANCZOS)
    return img


def call(method, url, key, data=None, ctype=None):
    import time
    for attempt in range(3):  # a slow moment on Snort's small server must not sink the run
        req = urllib.request.Request(url, data=data, method=method)
        req.add_header("Authorization", "Bearer " + key)
        req.add_header("User-Agent", "snort-cutout")
        if ctype:
            req.add_header("Content-Type", ctype)
        try:
            with urllib.request.urlopen(req, timeout=300) as r:
                return r.read()
        except urllib.error.HTTPError as e:
            if e.code < 500 or attempt == 2:
                raise
        except (TimeoutError, urllib.error.URLError, ConnectionError):
            if attempt == 2:
                raise
        time.sleep(10 * (attempt + 1))


def main():
    import json
    from rembg import new_session

    base = os.environ.get("SNORT_URL", "https://scan.sreday.com/snort").rstrip("/")
    key = os.environ["SNORT_CUTOUT_KEY"]
    job = os.environ["JOB"]
    if not job or "/" in job or ".." in job:
        sys.exit("bad job")
    info = json.loads(call("GET", f"{base}/api/cutouts/{job}", key))
    n = int(info.get("count", 0))
    session = new_session("birefnet-portrait")
    done = 0
    for i in range(n):
        img = Image.open(io.BytesIO(call("GET", f"{base}/api/cutouts/{job}/{i}", key)))
        buf = io.BytesIO()
        cutout(img, session).save(buf, "PNG")
        call("POST", f"{base}/api/cutouts/{job}/{i}", key, buf.getvalue(), "image/png")
        done += 1
        print(f"cut {done} of {n}", flush=True)


if __name__ == "__main__":
    main()
