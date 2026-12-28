"""Records what the Python app does with XI Booking's state and with taps on its local page, for parity_test.go.

    python golden_link.py <folder with xi_link.py> golden_link.json.gz 10            the set kept in git
    python golden_link.py <folder with xi_link.py> many.json.gz 300 seed             more
    XI_GOLDEN=many.json.gz go test ./internal/link -run Parity
"""
import copy
import datetime
import gzip
import json
import os
import random
import sys
import urllib.error

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "engine", "testdata"))
import golden  # noqa: E402  (reads the folder from the first argument)
import xi_core as core  # noqa: E402
import xi_link  # noqa: E402
import xi_patterns  # noqa: E402

golden.NoNodes.ok = True
golden.NoNodes.status = lambda self, ip, now=None: "unknown"
golden.NoNodes.box_report = lambda self, ip, now=None: {"ip": ip}
xi_link.threading.Thread = lambda *a, **k: type("Never", (), {"start": lambda self: None})()

KEEP = ["mode", "sceneId", "blackout", "zones", "applied", "setupDone", "settings", "localScenes", "beat"]
LETTERS = [["red", "green", "blue"], ["dimmer", "red", "green", "blue", "white"], ["haze", "fan"], ["relay"],
           ["pan", "tilt", "dimmer", "shutter"]]


class Tripped(Exception):
    pass


PICTURES = golden.pictures()


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).isoformat().replace("+00:00", "Z")


class Session:
    def __init__(self, r, name):
        self.r, self.t = r, 1_800_000_000.0
        cfg = golden.room()
        cfg["zones"] = [z for z in cfg["zones"] if not z.get("channels")]  # those only ever come from XI Booking
        cfg.update(booking_token="t" * 40, scenes_sent=r.random() < 0.5, scenes=[{"id": "mine", "name": "Mine", "looks": {"wall": {"mode": "solid"}}}])
        self.out = {"name": name, "config": copy.deepcopy(cfg), "start": self.t, "steps": []}
        self.dir = golden.tempfile.mkdtemp()
        os.mkdir(os.path.join(self.dir, "media"))
        for name, data in PICTURES.items():
            open(os.path.join(self.dir, "media", name), "wb").write(data)
        self.start(cfg)
        self.p = {"version": "0.0", "claim": 0, "sceneId": "", "scenes": [], "overrides": {}, "master": 1.0, "areaLevels": {}, "blackout": False,
                  "holdUntil": None, "cues": [], "media": [], "groups": [], "beat": {"on": False, "low": 30, "high": 100, "bar": False, "areas": []},
                  "test": None, "aiming": None, "updateCheck": None, "findBoxes": None, "quickColours": [], "quickTarget": "", "gridPins": [],
                  "setup": {"edits": [], "boxes": []}, "venue": None, "flash": None, "autopilot": None, "watch": None, "handedOver": False}
        self.n = self.made = 0

    def start(self, cfg):
        self.cfg = core.normalize_config(copy.deepcopy(cfg))
        last = self.cfg["last_played"]
        self.eng = core.Engine(self.cfg, self.dir)
        if last in self.eng.playlist:  # the Python app forgets it on the way (rescan loads the first pattern); Go doesn't
            self.eng.load(self.eng.playlist.index(last))
        self.eng.net = self.net = golden.Net()
        self.eng.clock = self.eng.mono = self.eng.beat_tracker.clock = lambda: self.t
        self.link = xi_link.Link(self.cfg, self.eng, app_version="test", now=lambda: self.t)
        self.link._send = lambda *a: None

    def ids(self):
        return [z["id"] for z in self.cfg["zones"]]

    def step(self, op, **a):
        """Do it, let the lights run a little, and write down everything that can be seen."""
        ln, eng = self.link, self.eng
        self.out["steps"].append(row := dict(copy.deepcopy(a), op=op))
        if op == "sync":
            ln._handle("sync", copy.deepcopy(a["state"]), None)
        elif op == "tap":
            row["did"] = bool(ln.apply_local(a["tap"]))
        elif op == "local":
            ln.go_local()
        elif op == "remote":
            ln.go_remote()
        elif op == "reported":
            ln._reported({0: None, 1: OSError("offline")}.get(a["code"], urllib.error.HTTPError("", a["code"], "", None, None)))
        elif op == "restart":
            self.start(json.loads(json.dumps(self.cfg)))
            ln, eng = self.link, self.eng
        row["frames"] = self.r.randint(1, 12)
        for _ in range(row["frames"]):
            self.t += 0.1
            self.net.sent = []
            try:
                eng.tick(0.1)
            except ValueError as e:  # the Python app trips on a zone resized while a pattern runs over the whole venue
                raise Tripped from e
            ln.fire_due_cues(ln.cue_now())
        st = json.loads(json.dumps(ln.status()))
        page = ln.local_snapshot()
        row["want"] = {
            "status": {k: st[k] for k in KEEP if k in st}, "sent": self.net.sent, "poll": eng.poll_ips(),
            "reports": [[r["kind"], r["body"].get("cueFired") or r["body"]["localChange"]["what"]] for r in ln._reports],
            "current": self.cfg["current_scene"], "master": self.cfg["master_level"], "areas": self.cfg["area_levels"], "beat": eng.beat,
            "looks": {z["id"]: z["look"] for z in self.cfg["zones"]}, "claim": self.cfg["link_claim"],
            "page": {k: page[k] for k in ("current", "quick", "targets", "target", "master", "blackout", "handedOver", "colours")},
            "pages": [s["id"] for s in page["scenes"]], "pilot": eng.autopilot_scene(), "watching": len(eng.watch_frames),
        }

    # ---- what someone does on XI Booking
    def look(self):
        return golden.any_look(self.r)

    def scene(self, sid):
        r = self.r
        return {"id": sid, "name": f"Scene {sid}", "fadeSeconds": r.choice([0, 0.5, 2]), "looks": {z: self.look() for z in self.ids() if r.random() < 0.8},
                "beat": r.choice([None, None, {"on": True, "low": 10, "high": 90, "bar": False, "areas": []}])}

    def group(self, gid):
        r = self.r
        jobs = r.choice(LETTERS)
        n = r.randint(1, 6)
        sections = r.choice([1, 1, 3]) if jobs[0] == "red" else 1
        ch = [{"job": j, "value": r.choice([0, 200]), **({"pixel": s} if sections > 1 else {})} for s in range(1, sections + 1) for j in jobs]
        return {"id": gid, "name": f"Group {gid}", "area": r.choice(["Stage", "Bar", "Hall", ""]), "ip": r.choice(["2.0.0.51", "2.0.0.52"]),
                "port": r.randrange(64), "start": r.choice([1, 40, 200]), "count": n, "reverse": r.random() < 0.3, "channels": ch,
                "spots": {"Bar": [[0.2, 0.3]] * n} if "pan" in jobs else {}, "map": golden.pars_map(n * sections) if r.random() < 0.5 else None}

    def edit(self):
        r = self.r
        self.made += 1
        e = {"id": f"edit{self.made}"}
        k = r.randrange(6)
        some = {"name": r.choice(["Stage left", "Bar"]), "area": r.choice(["Bar", "Stage", ""]), "enabled": r.random() < 0.7, "ip": "2.0.0.60", "universe": r.randrange(20),
                "cols": r.choice([4, 8, "many"]), "rows": r.choice([1, 2]), "layout": r.choice(["RGB", "l", "drgbw", "xyz"]), "brightness": round(r.random(), 2),
                "region": [round(r.random(), 2), 0, 0.9, 1], "flip_x": r.random() < 0.5, "look": {"mode": "off"}, "source": "booking"}
        fields = {f: some[f] for f in r.sample(sorted(some), r.randint(1, 5))}
        if k == 0:
            e.update(kind="zone", zone=f"new{self.made}", new=True, after=r.choice(self.ids() + ["gone"]), fields=fields)
        elif k <= 2:
            e.update(kind="zone", zone=r.choice(self.ids() + ["gone"]), fields=fields)
        elif k == 3 and len(self.ids()) > 3:
            e.update(kind="remove", zone=r.choice(self.ids()))
        elif k == 4:
            e.update(kind="order", zones=r.sample(self.ids(), r.randint(0, len(self.ids()))))
        else:
            every = {"gamma": r.choice([0.1, 1.5, 9]), "fps": r.choice([25, 31, 60]), "pan_dir": r.choice(["up", "sideways"]), "brightness": round(r.random(), 2),
                     "beat_nudge_ms": r.randint(-400, 400), "update_hour": r.randrange(30), "auto_update": r.random() < 0.5, "booking_token": "x",
                     "play": r.choice(["pattern:Plasma", "pattern:Nope", "pattern:" + r.choice(list(xi_patterns.PATTERNS))]), "hue": r.randrange(-90, 500), "contrast": "lots"}
            e.update(kind="settings", fields={f: every[f] for f in r.sample(sorted(every), r.randint(1, 4))})
        return e

    def change(self):
        r, p = self.r, self.p
        k = r.randrange(20)
        ids = self.ids()
        if k <= 2:
            p["scenes"] = [self.scene(f"s{i}") for i in range(r.randint(1, 4))]
        elif k <= 5 and p["scenes"]:
            p.update(sceneId=r.choice(p["scenes"])["id"], overrides={}, blackout=False)
            p.pop("sceneFade", None)
            if r.random() < 0.4:
                p["sceneFade"] = 0.3
        elif k <= 7:
            p["overrides"] = {**p["overrides"], r.choice(ids): self.look()}
        elif k == 8:
            p["overrides"] = {}
        elif k == 9:
            p.update(master=round(r.random(), 2), areaLevels={"Stage": round(r.random(), 2)})
        elif k == 10:
            p["blackout"] = not p["blackout"]
        elif k == 11:
            p["autopilot"] = r.choice([None, {"bpm": r.choice([120, 300]), "loops": 1, "scenes": [s["id"] for s in p["scenes"]] + ["gone"]}]) if p["scenes"] else None
        elif k == 12:
            p["groups"] = [self.group(f"g{i}") for i in range(4) if r.random() < 0.6]
        elif k == 13:
            p["setup"] = {"edits": (p["setup"]["edits"] + [self.edit()])[-5:], "boxes": r.choice([[], ["2.0.0.70", "nope", "2.0.0.51"]])}
        elif k == 14:
            p["test"] = r.choice([None, {"zone": r.choice(ids), "id": f"t{self.n}", "secondsLeft": 3, **r.choice([{}, {"light": 1}, {"light": 0, "channel": 1}])}])
            p["aiming"] = r.choice([None, {"zone": f"g{r.randrange(4)}", "light": r.randint(-1, 2), "pan": 0.25, "tilt": 0.75, "secondsLeft": 2}])
        elif k == 15:
            p["flash"] = r.choice([None, {"zones": {r.choice(ids): r.choice([None, [0, 1]])}, "secondsLeft": 1}])
            p["watch"] = r.choice([None, {"ip": "127.0.0.1", "port": r.randrange(6), "secondsLeft": 30}])
        elif k == 16:
            p["handedOver"] = not p["handedOver"]
        elif k == 17:
            p["claim"] += 1
        elif k == 18:
            p["beat"] = {"on": r.random() < 0.5, "low": r.randint(0, 100), "high": r.randint(0, 100), "bar": r.random() < 0.5, "areas": []}
            p.update(quickTarget=r.choice(["", "Stage", "Nope"]), gridPins=r.choice([[], ["s1", "s0"]]), quickColours=r.choice([[], [{"name": "Blue", "color": "#0000FF"}]]))
            p["venue"] = r.choice([None, golden.venue_of(dict(self.cfg))])
        elif p["scenes"]:
            p["cues"] = [{"id": f"c{self.n}/{i}", "at": iso(self.t + r.uniform(-1, 3)), "sceneId": r.choice(p["scenes"] + [{"id": "gone"}])["id"], "label": "x"} for i in range(r.randint(1, 3))]
            p["holdUntil"] = r.choice([None, None, iso(self.t + 1)])

    def play(self, steps):
        r = self.r
        taps = [{"kind": "back"}, {"kind": "master", "level": 40}, {"kind": "blackout", "on": True}, {"kind": "blackout", "on": False}, {"kind": "takeBack"},
                {"kind": "scene", "sceneId": "s0", "snap": True}, {"kind": "scene", "sceneId": "s1", "snap": False}, {"kind": "scene", "sceneId": "nope", "snap": False},
                {"kind": "colour", "name": "Blue", "target": "*"}, {"kind": "colour", "name": "Red", "target": "Stage"}, {"kind": "colour", "name": "Mauve", "target": "*"}]
        for _ in range(steps):
            k = r.random()
            if self.link._reports and k < 0.5:
                self.step("reported", code=r.choice([0, 0, 0, 1, 400, 500]))
            elif k < 0.7 and not self.link._reports:
                for _ in range(r.randint(1, 3)):
                    self.change()
                self.n += 1
                self.p["version"] = f"{self.n}.7"
                state = {k: v for k, v in self.p.items() if not (k == "venue" and v is None)}
                self.step("sync", state=dict(copy.deepcopy(state), changed=True, pollSeconds=5))
            elif k < 0.85:
                self.step("tap", tap=r.choice(taps))
            elif k < 0.9:
                self.step(r.choice(["local", "remote"]))
            elif k < 0.95:
                self.step("restart")
        return self.out

    def run(self, n):
        try:
            return self.play(n)
        except Tripped:
            self.out["steps"].pop()
            return self.out


def main():
    seed = sys.argv[4] if len(sys.argv) > 4 else "kept"
    out = {"files": {n: golden.b64(d) for n, d in PICTURES.items()}, "sessions": [Session(random.Random(f"{seed}/{n}"), f"{seed}/{n}").run(40) for n in range(int(sys.argv[3]))]}
    with open(sys.argv[2], "wb") as raw, gzip.GzipFile("", "wb", 9, raw, mtime=0) as f:
        f.write(json.dumps(out, separators=(",", ":")).encode())


main()
