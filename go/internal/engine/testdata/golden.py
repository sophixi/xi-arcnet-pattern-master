"""Records what the Python app does, for parity_test.go to hold the Go engine to.

    python golden.py <folder with xi_core.py> golden.json.gz              the set kept in git
    python golden.py <folder with xi_core.py> many.json.gz 500 [seed]     500 random shows
    XI_GOLDEN=many.json.gz go test ./internal/engine -run Parity
"""
import base64
import copy
import gzip
import json
import os
import random
import sys
import tempfile

import cv2
import numpy as np

sys.path.insert(0, sys.argv[1])
import xi_beat  # noqa: E402
import xi_core as core  # noqa: E402
import xi_patterns  # noqa: E402

NAMES = list(xi_patterns.PATTERNS)
b64 = lambda b: base64.b64encode(bytes(b)).decode()


class Net:
    def __init__(self):
        self.sent = []

    def rebind(self, ip):
        pass

    def send(self, ip, port, data):
        self.sent.append([ip, port, b64(data)])

    def end_frame(self):
        pass


class NoNodes:
    def __init__(self, *a, **k):
        pass

    def tick(self, *a, **k):
        pass

    def close(self):
        pass


core.NodeWatcher = NoNodes


class Show:
    """One run of the engine: what was done to it, and what it sent."""

    def __init__(self, name, config, venue=None, files=None):
        self.dir = tempfile.mkdtemp()
        os.mkdir(os.path.join(self.dir, "media"))
        for f, data in (files or {}).items():
            open(os.path.join(self.dir, "media", f), "wb").write(data)
        self.out = {"name": name, "config": copy.deepcopy(config), "venue": venue, "ticks": [],
                    "files": {f: b64(d) for f, d in (files or {}).items()}}
        self.cfg = core.normalize_config(copy.deepcopy(config))
        self.out["normal"] = copy.deepcopy(self.cfg)
        self.t = 1000.0
        self.eng = core.Engine(self.cfg, self.dir)
        self.eng.net = self.net = Net()
        self.eng.clock = self.eng.mono = self.eng.beat_tracker.clock = lambda: self.t
        if venue:
            self.eng.venue = core.venue_maps(venue, self.cfg["zones"])
        self.todo = []

    def do(self, op, **a):
        e = self.eng
        if op == "look":
            e.set_look(a["zone"], a["look"], a.get("fade", 0), a.get("start"))
        elif op == "scene":
            e.apply_scene(a["id"], a.get("fade"), a.get("keep", ()), xi_beat.normalize_beat(a["beat"]) if a.get("beat") else None)
        elif op == "beat":
            e.beat = xi_beat.normalize_beat(a["beat"])
        elif op == "packet":
            data = xi_beat.beat_packet(a["device"], a["bpm"], beat=a["beat"])
            a = {"data": b64(data)}
            e.beat_tracker.feed(data)
        elif op == "autopilot":
            e.set_autopilot(a["pilot"], a.get("keep", ()))
        elif op == "test":
            e.remote_test = dict(a["test"], id="t") if a["test"] else None
        elif op == "aim":
            e.remote_aim = a["aim"]
        elif op == "flash":
            e.flash = a["flash"]
        elif op == "config":  # settings or zones changed; looks stay
            keep = {z["id"]: z["look"] for z in self.cfg["zones"]}
            new = core.normalize_config(dict(self.cfg, **a["set"]))
            for z in new["zones"]:
                z["look"] = keep.get(z["id"], z["look"])
            for zid in keep.keys() - {z["id"] for z in new["zones"]}:
                e.forget_zone(zid)
            self.cfg.clear()
            self.cfg.update(new)
            a = {"config": copy.deepcopy(self.cfg)}
        elif op == "play":
            e.load(e.playlist.index(a["entry"]))
        elif op == "set":
            setattr(e, a["name"], a["value"])
            if a["name"] == "paused":
                e.pattern_dt = 0.0  # else patterns in Beat sync's areas keep going while paused; Go stops them
        else:
            raise ValueError(op)
        self.todo.append(dict(a, op=op))

    def tick(self, dt=1 / 60, check=True):
        self.t += dt
        self.net.sent = []
        self.eng.tick(dt)
        row = {"dt": dt, "do": self.todo}
        self.todo = []
        if self.eng.error:
            raise RuntimeError(self.eng.error)
        if check:
            row["grids"] = [None if g is None else b64(g[..., ::-1].tobytes()) for g in self.eng.zone_grids]
            row["sent"] = self.net.sent
        self.out["ticks"].append(row)

    def run(self, seconds, dt=1 / 60, checks=2):
        n = max(1, round(seconds / dt))
        every = max(1, n // checks)
        for i in range(n):
            self.tick(dt, (n - 1 - i) % every == 0)

    def done(self):
        return self.out


def zone(zid, **kw):
    return dict(core.DEFAULT_ZONE, name=zid, id=zid, ip="127.0.0.1", look={}, **kw)


SECTIONS = [{"job": j, "value": 0, "pixel": p} for p in range(1, 9) for j in ("red", "green", "blue")]


def stage():
    """Six upright bars of 8 sections in two rows, one hung upside down."""
    xy, at = [], []
    for b in range(6):
        for s in range(8):
            along = 7 - s if b == 1 else s
            xy.append([(b % 3) / 2, round((b // 3) * 0.55 + along * 0.45 / 7, 4)])
            at.append([b, along])
    return {"rows": 30, "cols": 25, "xy": xy, "bars": 6, "len": 8, "at": at, "gap": [12.0, 2.9]}


def pars_map(n):
    return {"rows": 6, "cols": 20, "xy": [[round(i / max(1, n - 1), 4), 0.5] for i in range(n)]}


def room(gamma=1.0):
    """An array, a stage with bars, pars that share the stage's area, moving heads and a haze and relay box."""
    ch = lambda *jobs: [{"job": j, "value": v} for j, v in jobs]
    return {"config_version": 2, "gamma": gamma, "zones": [
        zone("array", rows=12, cols=35, layout="L", row_per_universe=True, subnet=3, area="Array"),
        zone("bars", cols=48, channels=SECTIONS, map=stage(), universe=1, area="Stage"),
        zone("pars", cols=5, layout="DRGBW", map=pars_map(5), universe=2, area="Stage"),
        zone("wall", rows=2, cols=9, layout="GRBA", serpentine=True, flip_x=True, universe=3, area="Wall", region=[0.1, 0.2, 0.5, 0.6]),
        zone("heads", cols=3, universe=4, area="Heads", flip_x=True,
             channels=ch(("pan", 0), ("panFine", 0), ("tilt", 0), ("tiltFine", 0), ("dimmer", 0), ("red", 0), ("green", 0), ("blue", 0),
                         ("white", 0), ("strobe", 7), ("speed", 40)),
             spots={"Parked": [[0.1, 0.2]], "Bar": [[0.3, 0.4], [0.5, 0.6], [0.7, 0.8]], "Floor": [[0.9, 0.15]]}),
        zone("fx", cols=1, universe=5, area="Heads", channels=ch(("dimmer", 0), ("haze", 0), ("fan", 0), ("relay", 0), ("amber", 0), ("uv", 0))),
    ]}


def venue_of(cfg):
    """All of a room's lights on one grid."""
    cfg = core.normalize_config(copy.deepcopy(cfg))
    n = len(cfg["zones"])
    out, bar = {}, 0
    for i, z in enumerate(cfg["zones"]):
        px = z["rows"] * z["cols"]
        out[z["id"]] = {"xy": [[round((k % z["cols"]) / max(1, z["cols"] - 1), 4), round((i + (k // z["cols"]) / z["rows"]) / n, 4)] for k in range(px)],
                        "at": [[bar + k, 0] for k in range(px)]}
        bar += px
    return {"rows": 40, "cols": 48, "bars": bar, "len": 1, "gap": [3.5, 2.5], "zones": out}


COLOURS = {"color": "#ff2010", "colors": ["#00ff40", "#2030ff"], "amounts": [1, 3, 2], "color2": "#100820"}


def pictures():
    a = np.zeros((37, 90, 3), np.uint8)
    a[..., 0] = np.linspace(0, 255, 90).astype(np.uint8)
    a[..., 1] = np.linspace(255, 0, 37).astype(np.uint8)[:, None]
    a[8:20, 20:50, 2] = 255
    return {"wide.png": cv2.imencode(".png", a)[1].tobytes(), "tall.png": cv2.imencode(".png", a.transpose(1, 0, 2))[1].tobytes()}


def patterns():
    """Every pattern on every kind of zone, on the main picture and across the venue."""
    for name in NAMES:
        s = Show(f"pattern {name}", room(), venue_of(room()))
        s.do("play", entry="pattern:" + name)
        for i in range(1, 6):
            s.do("look", zone=i, look=dict(COLOURS, mode="pattern", pattern=name, colorBy=core.COLOR_BY[i % len(core.COLOR_BY)], colorEvery=1.5))
        s.do("look", zone=0, look={"mode": "pattern", "pattern": name})
        s.run(3, 1 / 24)
        s.do("look", zone=0, look={})
        s.do("look", zone=3, look={})
        for i in (1, 2):
            s.do("look", zone=i, look=dict(COLOURS, mode="pattern", pattern=name, turn=90, mirror="sides", reverse=True, low=0.5, high=0.65, offset=0.6, speed=1.7, scale=1.4), fade=0.8)
        s.run(1, 1 / 24, 2)
        for i in range(6):
            s.do("look", zone=i, look=dict(COLOURS, mode="pattern", pattern=name, wide=True, turn=30 * (len(name) % 3), mirror="none" if len(name) % 2 else "both"))
        s.run(1, 1 / 24, 1)
        yield s.done()


MODES = ["follow", "solid", "pattern", "pattern", "pattern", "draw", "media", "off"]


def any_look(r, deep=True):
    hexes = lambda: "#%06x" % r.randrange(1 << 24)
    if deep and r.random() < 0.2:
        return {"steps": [{"look": any_look(r, False), "loops": r.choice([1, 1, 2])} for _ in range(r.randint(1, 4))], "cycle": r.randint(1, 8)}
    lk = {"mode": r.choice(MODES), "color": hexes(), "color2": r.choice(["#000000", hexes()]), "level": r.choice([1, 1, r.random()]),
          "colors": [hexes() for _ in range(r.choice([0, 0, 1, 2, 4]))], "amounts": [r.randint(1, 5) for _ in range(3)],
          "colorBy": r.choice(core.COLOR_BY), "colorEvery": r.choice([0, 0, r.uniform(0.1, 4)]), "colorBlend": r.choice(["soft", "hard"]),
          "pattern": r.choice(NAMES), "speed": r.choice([0, 1, 1, round(r.uniform(0, 4), 2)]), "scale": r.choice([1, 1, round(r.uniform(0.25, 4), 2)]),
          "turn": r.choice([0, 0, 90, 180, 270, r.randrange(360)]), "mirror": r.choice(["none", "none"] + list(core.MIRRORS)),
          "reverse": r.random() < 0.2, "low": r.choice([0, 0, r.random()]), "high": r.choice([1, 1, r.random()]), "offset": r.choice([1, 1, 0, round(r.uniform(0, 2), 2)]),
          "media": r.choice(["wide.png", "tall.png"]), "pixels": r.choice(["9090/0909/9999", "123456789", "05/50/99/11/22", "9" * 60]),
          "aim": r.choice(["", "Bar", "Bar|Floor", "Nope|Floor|Bar"]), "sweep": r.randint(0, 2), "haze": r.randint(0, 3),
          "switch": r.choice(["keep", "on", "off"]), "wide": r.random() < 0.3}
    if deep is not None and r.random() < 0.25:
        lk["picks"] = [{"lights": r.sample(range(8), r.randint(1, 3)), "look": any_look(r, None)} for _ in range(r.randint(1, 2))]
        lk["lightLevels"] = {str(r.randrange(8)): round(r.random(), 3) for _ in range(2)}
    return lk


def change(r, s):
    """One thing someone may do during a show."""
    n = len(s.cfg["zones"])
    k = r.randrange(26)
    ids = [z["id"] for z in s.cfg["zones"]]
    if k < 9:
        s.do("look", zone=r.randrange(n), look=any_look(r), fade=r.choice([0, 0.1, 0.4, 1.5]))
    elif k < 11:  # a slider nudged
        i = r.randrange(n)
        s.do("look", zone=i, look=dict(s.cfg["zones"][i]["look"], level=round(r.random(), 2)), fade=0.3)
    elif k < 14 and s.cfg["scenes"]:
        s.do("scene", id=r.choice(s.cfg["scenes"])["id"], fade=r.choice([None, 0, 0.3]), keep=r.sample(ids, 1) if r.random() < 0.3 else [])
    elif k == 14:
        s.do("beat", beat={"on": r.random() < 0.8, "low": r.randint(0, 100), "high": r.randint(0, 100), "bar": r.random() < 0.5, "areas": r.choice([[], ["Stage"], ["Array", "Wall"]])})
    elif k == 15:
        s.do("config", set={"master_level": round(r.random(), 2), "area_levels": {"Stage": round(r.random(), 2)}})
    elif k == 16:
        s.do("config", set={"brightness": round(r.uniform(0.2, 0.9), 2), "contrast": round(r.uniform(0.3, 2), 2), "hue": r.randrange(360), "tint": round(r.random(), 2)})
    elif k == 17:
        s.do("config", set={"pattern_speed": round(r.uniform(0, 3), 2), "pattern_scale": round(r.uniform(0.3, 3), 2), "pan_dir": r.choice(["left", "right", "up", "down"]),
                            "pan_speed": round(r.random(), 2), "beat_nudge_ms": r.randint(-100, 100), "grayscale": r.random() < 0.3})
    elif k == 18:
        s.do("play", entry=r.choice(s.eng.playlist))
    elif k == 19:
        s.do("test", test=r.choice([None, {"zone": r.choice(ids), "start": s.t, "until": s.t + 3, "light": r.choice([None, 0, 2]), "channel": r.choice([None, 1, 3])}]))
    elif k == 20:
        s.do("aim", aim={"zone": "heads", "light": r.randint(-1, 2), "pan": round(r.random(), 3), "tilt": round(r.random(), 3), "until": s.t + 0.5})
    elif k == 21:
        s.do("flash", flash={"zones": {r.choice(ids): r.choice([None, [0, 2]])}, "until": s.t + 0.4})
    elif k == 22 and s.out["ticks"]:  # paused before its first frame the Python app has no picture; Go draws one
        s.do("set", name=r.choice(["paused", "blackout", "handed_over"]), value=True)
    elif k == 23:
        zones = copy.deepcopy(s.cfg["zones"])
        z = r.choice(zones)
        what = r.randrange(4)
        if what == 0 and len(zones) > 2:
            zones.remove(z)
        elif what == 1:
            z["enabled"] = not z["enabled"]
        elif what == 2:
            z["universe"] = r.randrange(16)
        else:
            z["brightness"] = round(r.random(), 2)
        s.do("config", set={"zones": zones})
    elif s.cfg["scenes"]:
        s.do("autopilot", pilot={"scenes": [c["id"] for c in s.cfg["scenes"]], "loops": 1, "bpm": r.choice([120, 174, 300])} if r.random() < 0.7 else None)


def shows(count, seed):
    """Whole shows with random things happening."""
    for n in range(int(os.environ.get("XI_FROM", 0)), count):
        r = random.Random(f"{seed}/{n}")
        cfg = room(r.choice([1.0, 2.2]))
        for i in range(3):
            cfg.setdefault("scenes", []).append({"id": f"s{i}", "name": f"Scene {i}", "fade": r.choice([0, 0.5, 2]),
                                                 "looks": {z["id"]: any_look(r) for z in cfg["zones"] if r.random() < 0.7},
                                                 **({"beat": {"on": True, "low": 20, "high": 90}} if r.random() < 0.3 else {})})
        s = Show(f"show {seed}/{n}", cfg, venue_of(cfg) if r.random() < 0.8 else None, pictures())
        dj, bpm, next_beat, beat = r.random() < 0.6, r.choice([95, 128, 174]), s.t, 0
        for _ in range(14):
            for _ in range(r.randint(1, 3)):
                change(r, s)
            dt = r.choice([1 / 60, 1 / 30, 1 / 24])
            steps = r.randint(3, 25)
            for i in range(steps):
                while dj and s.t >= next_beat:
                    s.do("packet", device=2, bpm=bpm, beat=beat % 4 + 1)
                    beat += 1
                    next_beat += 60 / bpm
                s.tick(dt, i == steps - 1 or i == 1 or "XI_EVERY" in os.environ)
            for name in ("paused", "blackout", "handed_over"):
                if getattr(s.eng, name):
                    s.do("set", name=name, value=False)
        yield s.done()


def odd_looks():
    """Settings as they may arrive, and what the app makes of them."""
    r = random.Random(5)
    junk = [None, "", "x", "7", -3, 0.5, 1e9, True, [], {}, ["#fff"], float(2)]
    out = []
    for i in range(300):
        lk = any_look(r)
        for k in r.sample(sorted(lk), min(len(lk), r.randint(0, 3))):
            words = k in ("media", "text", "aim")  # turned into words, which Python spells its own way ("True", "2.0")
            lk[k] = r.choice(["", "x", "7", None] if words else junk)
        try:
            out.append([lk, core.normalize_look(copy.deepcopy(lk))])
        except TypeError:
            pass  # a list or dict where a word belongs stops the Python app; Go takes the usual value
    return out


def main():
    many = len(sys.argv) > 3
    seed = sys.argv[4] if len(sys.argv) > 4 else "kept"
    out = {"looks": odd_looks(), "shows": list(shows(int(sys.argv[3]), seed)) if many else list(patterns()) + list(shows(12, seed))}
    with open(sys.argv[2], "wb") as raw, gzip.GzipFile("", "wb", 9, raw, mtime=0) as f:
        f.write(json.dumps(out, separators=(",", ":")).encode())


if __name__ == "__main__":
    main()
