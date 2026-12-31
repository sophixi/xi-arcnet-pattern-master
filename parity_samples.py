"""Writes sample values of the patterns and colours for XI Booking's preview tests.

XI Booking draws the same patterns in its preview (src/lib/lighting-preview.ts, lighting-colours.ts). After changing a
pattern or the colour maths here, run

    python parity_samples.py ../xi-booking-software/src/lib/lighting-parity.json

and XI Booking's src/lib/lighting-parity.test.ts says whether the preview still matches the lights.
"""
import json
import sys

import numpy as np

import xi_core as core
import xi_patterns

# built on numpy's random numbers: the preview moves the same way but not light for light
RANDOM = {"Noise", "Fire", "Row Cascade (random)", "Column Rain", "Sparkle", "Static", "Twinkle", "Equalizer",
          "Fireflies", "Lightning"}
SLOWED = {"Stabs"}  # flashes: the preview plays it at a quarter of the speed
TIMES = [0.4, 1.7, 5.3]
RGB = [{"job": j, "pixel": p} for p in range(1, 9) for j in ("red", "green", "blue")]


def stage():
    """Two rows of three upright 8-section bars, the second bar hung upside down, as XI Booking sends it."""
    xy, at = [], []
    for b in range(6):
        for s in range(8):
            along = 7 - s if b == 1 else s
            xy.append([(b % 3) / 2, round((b // 3) * 0.55 + along * 0.45 / 7, 4)])
            at.append([b, along])
    return {"rows": 30, "cols": 25, "xy": xy, "bars": 6, "len": 8, "at": at, "gap": [12.0, 2.9]}


def zone(kind):
    base = dict(core.DEFAULT_ZONE, ip="127.0.0.1", id=kind, area=kind, rows=1)
    if kind == "stage":
        return core.normalize_zone(dict(base, cols=48, channels=RGB, map=stage()))
    if kind == "array":
        return core.normalize_zone(dict(base, rows=12, cols=35, layout="RGB"))
    return core.normalize_zone(dict(base, cols=8, layout="RGB"))


def frame(kind, look, t):
    eng = core.Engine(core.normalize_config({"zones": [zone(kind)]}))
    z = eng.cfg["zones"][0]
    eng.colour_clock = t
    return eng.render_look(z, core.normalize_look(dict({"mode": "pattern", "color": "#ffffff"}, **look)), "cur", t)


def main(path):
    out = {"map": stage(), "patterns": [], "colours": []}
    for name in xi_patterns.PATTERNS:
        if name in RANDOM | SLOWED:
            continue
        for kind in ("stage", "array", "row"):
            for t in TIMES:
                v = frame(kind, {"pattern": name}, t)[..., 0].reshape(-1)
                out["patterns"].append({"pattern": name, "on": kind, "t": t, "v": v[:: 11 if kind == "array" else 1].tolist()})
    # turned, mirrored, reversed and offset
    for name, look in ([("Rise", {"turn": a}) for a in (45, 90, 180, 270)] + [("Row Cascade (offset)", {"turn": a}) for a in (30, 90, 180)]
                       + [("Bar Fill", {"offset": 0}), ("Bar Fill", {"mirror": "sides", "offset": 2}), ("Ping Pong", {"mirror": "both", "turn": 180, "offset": 0.5}),
                          ("Stripes", {"mirror": "sides"}), ("Stripes", {"turn": 60, "mirror": "ends"}), ("Bounce", {"turn": 90}), ("Scanner", {"turn": 135}), ("Burst", {"reverse": True}), ("Swap", {"turn": 90})]
                       + [(n, {"reverse": True}) for n in ("Ripples", "Tunnel", "Spiral", "Diamonds", "Radar Sweep")]):
        for kind in ("stage", "array", "row"):
            for t in TIMES:
                v = frame(kind, dict(look, pattern=name), t)[..., 0].reshape(-1)
                out["patterns"].append({"pattern": name, "look": look, "on": kind, "t": t, "v": v[:: 11 if kind == "array" else 1].tolist()})
    # bar patterns, from bar to bar both ways (and an angle in between, which goes to the nearest)
    for name, cls in xi_patterns.PATTERNS.items():
        if name in RANDOM or not cls.along:
            continue
        for look in ({"turn": 90}, {"turn": 270}, {"turn": 240, "mirror": "sides", "scale": 2}):
            for t in TIMES:
                v = frame("stage", dict(look, pattern=name), t)[..., 0].reshape(-1)
                out["patterns"].append({"pattern": name, "look": look, "on": "stage", "t": t, "v": v.tolist()})
    # made for the wall: turned upside down, and mirrored
    for name, cls in xi_patterns.PATTERNS.items():
        for look in ({"turn": 180}, {"turn": 200, "mirror": "both", "scale": 1.6}) if cls.wall and name not in SLOWED else ():
            for kind in ("stage", "row"):
                for t in TIMES:
                    v = frame(kind, dict(look, pattern=name), t)[..., 0].reshape(-1)
                    out["patterns"].append({"pattern": name, "look": look, "on": kind, "t": t, "v": v.tolist()})
    three = {"pattern": "Gradient", "color": "#ff0000", "colors": ["#00ff00", "#0000ff"], "amounts": [1, 3, 2], "color2": "#101010"}
    for by in core.COLOR_BY:
        for blend in ("soft", "hard"):
            for every in (0, 2):
                look = dict(three, colorBy=by, colorBlend=blend, colorEvery=every, mirror="sides" if every else "none")
                for kind in ("stage", "row"):
                    v = frame(kind, look, 5.7).reshape(-1, 3)[:, ::-1]
                    out["colours"].append({"look": look, "on": kind, "t": 5.7, "rgb": v[::5 if kind == "stage" else 1].tolist()})
    # a brightness range, over black and over a coloured background
    for look in ({"low": 0.8}, {"low": 0.5, "high": 0.65}, {"low": 0.4, "color2": "#200840"}, {"low": 1, "colors": ["#00ff00", "#0000ff"]},
                 {"low": 0.5, "high": 0.9, "colors": ["#00ff00"], "colorBlend": "hard"}, {"low": 0.3, "high": 0.7, "colors": ["#00ff00"], "colorBy": "bars", "colorEvery": 2}):
        look = dict({"pattern": "Chevron", "color": "#ff2060", "colorBy": "brightness", "colorBlend": "soft", "colorEvery": 0}, **look)
        for kind in ("stage", "row"):
            v = frame(kind, look, 5.7).reshape(-1, 3)[:, ::-1]
            out["colours"].append({"look": look, "on": kind, "t": 5.7, "rgb": v[::5 if kind == "stage" else 1].tolist()})
    with open(path, "w") as f:
        json.dump(out, f, separators=(",", ":"))
    print(f"{len(out['patterns'])} pattern samples, {len(out['colours'])} colour samples")


if __name__ == "__main__":
    np.seterr(all="raise", under="ignore")
    main(sys.argv[1])
