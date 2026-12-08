"""The clean-up's two promises, on a drawn picture (no model, no photo):
the grey left between strands of dark hair goes, and a grey shirt on the
grey backdrop stays whole. Run by the cut-out workflow before every job:
python3 snort/cutout/test_cut.py
"""
import os
import sys

import numpy as np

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


if __name__ == "__main__":
    main()
