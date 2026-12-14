"""The clean-up's two promises, on a drawn picture (no model, no photo):
the grey left between strands of dark hair goes, and a grey shirt on the
grey backdrop stays whole. Run by the cut-out workflow before every job:
python3 snort/cutout/test_cut.py
"""
import os
import sys

import numpy as np
from scipy import ndimage as nd

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cut  # noqa: E402


def picture():
    h, w = 1200, 900
    B = 0.5
    C = np.full((h, w, 3), B, np.float32)
    a = np.zeros((h, w), np.float32)
    yy, xx = np.mgrid[:h, :w]
    hair = (xx - 450) ** 2 / 200.0 ** 2 + (yy - 330) ** 2 / 230.0 ** 2 <= 1
    C[hair] = 0.08
    a[hair] = 1
    gap = (abs(xx - 300) < 5) & (yy > 250) & (yy < 420)  # backdrop between strands, open to the outside
    gap |= (abs(yy - 300) < 5) & (xx < 300) & (xx > 200)
    C[gap] = B
    shirt = (yy > 600) & (xx > 80) & (xx < 820)
    C[shirt] = 0.72
    shade = shirt & (xx > 560)  # the shaded side: the backdrop's own grey, up to the outline
    C[shade] = B + 0.02 * np.sin(yy[shade] / 7.0)[:, None]
    a[shirt] = 1
    neck = (yy >= 540) & (yy <= 600) & (abs(xx - 450) < 90)
    C[neck] = 0.6
    a[neck] = 1
    return C, a, gap, shade


def main():
    C, a, gap, shade = picture()
    cleaned = cut.clean(C, a)
    out, mended = cut.mend(C, a, cleaned)
    an = out[..., 3]
    lost = float((an[shade] < 0.9).mean())
    assert lost < 0.01, f"the shaded shirt lost {lost:.1%}"
    assert mended == 0, "the clean-up itself must leave the shirt whole"
    left = float((an[gap] > 0.5).mean())
    assert left < 0.05, f"{left:.1%} of the grey between strands is left"
    # the check after the fact: a hole made on purpose is put back from the creation
    holed = cleaned.copy()
    holed[700:900, 600:760, 3] = 0
    back, n = cut.mend(C, a, holed)
    assert n == 1 and back[700:900, 600:760, 3].min() > 0.9, "a wide hole was not put back"
    print("cut-out clean-up: ok")
    more_room()


def more_room():
    """A person cut by the bottom and the left edge gets room past both, keeps
    every pixel of their own, and gets nothing past the edge they do not touch.
    The fill model is stood in for by one that paints the strips in the
    nearest known colour (the real one is 200 MB)."""
    from PIL import Image

    H, W = 700, 500
    px = np.zeros((H, W, 4), np.uint8)
    yy, xx = np.mgrid[:H, :W]
    body = (yy >= 350) & (xx < 380)  # a torso that runs out of the bottom and the left side
    head = (xx - 220) ** 2 + (yy - 200) ** 2 < 110 ** 2
    px[body] = (40, 40, 60, 255)
    px[head] = (200, 160, 140, 255)

    def paint(rgb, mask):
        out = rgb.copy()
        idx = nd.distance_transform_edt(mask, return_distances=False, return_indices=True)
        return out[idx[0], idx[1]]

    out, edges = cut.extend(Image.fromarray(px, "RGBA"), paint)
    o = np.asarray(out)
    pb, ps, seam = round(H * cut.PAD_BOTTOM), round(W * cut.PAD_SIDE), cut.SEAM
    assert edges == 2 and o.shape[:2] == (H + pb, W + ps), f"size {o.shape}, edges {edges}"
    same = o[:H - seam, ps + seam:ps + W] == px[:H - seam, seam:]
    assert same.all(), "the person's own pixels changed"
    assert (o[H + pb - 1, ps:ps + 300, 3] > 200).all(), "the torso does not reach the new bottom edge"
    assert (o[500, :ps, 3] > 200).all(), "the body does not continue past the left edge"
    assert (o[:300, :ps, 3] == 0).all(), "something was painted beside the head"
    whole, none = cut.extend(Image.fromarray(np.where(head[..., None], px, 0).astype(np.uint8), "RGBA"), paint)
    assert none == 0 and whole.size == (W, H), "a person who touches no edge must come back as they are"
    print("more room past cut edges: ok")


if __name__ == "__main__":
    main()
