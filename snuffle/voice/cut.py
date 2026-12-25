#!/usr/bin/env python3
"""cut.py <folder with f1.mp3 f2.mp3 ... m1.mp3 ...>
Cuts long takes (one per list in phrases.json, a pause of more than a second
between phrases) into single phrases and packs them per voice: f.json and
m.json, {"phrase": "<mp3, base64>"}. Needs ffmpeg."""
import base64, json, pathlib, re, subprocess, sys

HERE, takes = pathlib.Path(__file__).resolve().parent, pathlib.Path(sys.argv[1])
lists = json.loads((HERE / "phrases.json").read_text())
for voice in "fm":
    pack = {}
    for n, phrases in enumerate(lists, 1):
        src = str(takes / f"{voice}{n}.mp3")
        log = subprocess.run(["ffmpeg", "-hide_banner", "-i", src, "-af", "silencedetect=noise=-38dB:d=0.7", "-f", "null", "-"], capture_output=True, text=True).stderr
        h, m, s = re.search(r"Duration: (\d+):(\d+):([\d.]+)", log).groups()
        end = int(h) * 3600 + int(m) * 60 + float(s)
        quiet = [(float(a), float(b)) for a, b in re.findall(r"silence_start: ([\d.]+)[\s\S]*?silence_end: ([\d.]+)", log)]
        edges = [0.0] + [x for q in quiet if q[1] < end - .1 for x in q] + [next((a for a, b in quiet if b >= end - .1), end)]
        parts = list(zip(edges[::2], edges[1::2]))
        if len(parts) != len(phrases):
            sys.exit(f"{src}: {len(parts)} parts for {len(phrases)} phrases")
        for text, (a, b) in zip(phrases, parts):
            a, b = max(0, a - .015), min(end, b + .06)
            f = f"silenceremove=start_periods=1:start_threshold=-50dB,afade=t=in:d=0.005,areverse,afade=t=in:d=0.03,areverse"
            mp3 = subprocess.run(["ffmpeg", "-v", "error", "-ss", f"{a:.3f}", "-to", f"{b:.3f}", "-i", src, "-af", f, "-ac", "1", "-ar", "44100", "-b:a", "64k", "-f", "mp3", "-"], capture_output=True, check=True).stdout
            pack[text] = base64.b64encode(mp3).decode()
    (HERE / f"{voice}.json").write_text(json.dumps(pack, indent=0) + "\n")
    print(voice, len(pack), "phrases,", (HERE / f"{voice}.json").stat().st_size // 1024, "KB")
