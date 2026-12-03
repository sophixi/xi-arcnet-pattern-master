"""
XI Pattern Master — link to XI Booking (Lighting → Live on staff phones).

Pairing: Settings → Phone control → Connect asks XI Booking for a 6-digit code and shows it; someone types it on
Lighting → Setup; the PC then gets its own key (kept in xi_config.json as booking_token).

Once paired the PC only ever calls out (nothing is opened at the venue):
  GET  /api/public/lighting/device?v=<version>   what should be playing (scenes, live changes, dimmers, cues)
  POST /api/public/lighting/device                {"status": …} its zones and box health, or {"cueFired": id}

Remote mode applies what XI Booking says. Any change made on this PC switches to Local mode, and XI Booking's
changes wait until someone presses Back to remote here or Take back control in XI Booking. Tonight's cues are
copied here and fire on this PC's clock, so they still fire if the internet drops. The last state is saved, so a
restart with no internet comes back the same.

The network calls run on one background thread; everything that touches the engine runs on the main (Tk) thread
through tick().
"""
import datetime
import json
import queue
import threading
import time
import urllib.error
import urllib.request

import xi_core as core

PAIR_PATH = "/api/public/lighting/pair"
DEVICE_PATH = "/api/public/lighting/device"
STATUS_EVERY = 30.0
RETRY_AFTER_ERROR = 15.0
TIMEOUT = 8.0


def _parse_time(s):
    try:
        return datetime.datetime.fromisoformat(str(s).replace("Z", "+00:00")).timestamp()
    except (TypeError, ValueError):
        return None


class Link:
    def __init__(self, cfg, engine, app_version="dev", now=time.time):
        self.cfg = cfg
        self.engine = engine
        self.app_version = app_version
        self.now = now
        self.mode = "remote"           # or "local"
        self.state = "off"             # off | pairing | paired
        self.message = ""
        self.pair_code = ""
        self._pair_key = ""
        self._pair_next = 0.0
        self._next_sync = 0.0
        self._next_status = 0.0
        self._status_dirty = True
        self._busy = False
        self._jobs = queue.Queue()
        self._results = queue.Queue()
        self.payload = cfg["link_cache"] or None
        self.version = ""
        self.last_ok = 0.0
        self.fired = set()
        self._cue_check = now()        # cues before start-up never fire late
        self.on_change = None          # app hook: refresh screens after XI Booking changed something
        if cfg["booking_token"]:
            self.state = "paired"
            if self.payload:
                self.apply(self.payload, first=True)
        threading.Thread(target=self._worker, daemon=True).start()

    # ------------------------------------------------------------ network (background thread) ----
    def _worker(self):
        while True:
            kind, args = self._jobs.get()
            try:
                self._results.put((kind, self._call(*args), None))
            except Exception as e:  # network down, server error: reported, retried later
                self._results.put((kind, None, e))

    def _call(self, method, path, body=None, token=""):
        url = self.cfg["booking_url"] + path
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(url, data=data, method=method)
        req.add_header("Content-Type", "application/json")
        req.add_header("User-Agent", f"XI-Pattern-Master/{self.app_version}")
        if token:
            req.add_header("Authorization", f"Bearer {token}")
        try:
            with urllib.request.urlopen(req, timeout=TIMEOUT) as r:
                return json.loads(r.read().decode() or "{}")
        except urllib.error.HTTPError as e:
            if e.code == 401:
                return {"unpaired": True}
            raise

    def _send(self, kind, *args):
        self._busy = True
        self._jobs.put((kind, args))

    # ------------------------------------------------------------ pairing ----
    def start_pairing(self):
        self.state = "pairing"
        self.pair_code = ""
        self.message = "Asking XI Booking for a code…"
        self._send("pair_start", "POST", PAIR_PATH, {})

    def cancel_pairing(self):
        self.state = "paired" if self.cfg["booking_token"] else "off"
        self.pair_code = ""
        self.message = ""

    def unpair(self):
        self.cfg["booking_token"] = ""
        self.cfg["link_cache"] = {}
        self.cfg["scenes_sent"] = False
        self.payload = None
        self.state = "off"
        self.message = "Not connected to XI Booking."

    # ------------------------------------------------------------ local / remote ----
    def go_local(self):
        """Someone changed something on this PC: stop applying XI Booking's changes until handed back."""
        if self.state == "paired" and self.mode != "local":
            self.mode = "local"
            self._status_dirty = True

    def go_remote(self):
        self.mode = "remote"
        self._status_dirty = True
        if self.payload:
            self.apply(self.payload, first=True)

    # ------------------------------------------------------------ main thread ----
    def tick(self):
        """Call often from the Tk loop. Returns True when something on screen should refresh."""
        changed = False
        while True:
            try:
                kind, res, err = self._results.get_nowait()
            except queue.Empty:
                break
            self._busy = False
            changed |= self._handle(kind, res, err)
        t = self.now()
        if not self._busy:
            if self.state == "pairing" and self._pair_key and t >= self._pair_next:
                self._send("pair_wait", "GET", f"{PAIR_PATH}?key={self._pair_key}")
            elif self.state == "paired":
                if t >= self._next_status and (self._status_dirty or t - self._last_status_at() >= STATUS_EVERY):
                    self._next_status = t + 2
                    self._send("status", "POST", DEVICE_PATH, {"status": self.status()}, self.cfg["booking_token"])
                elif t >= self._next_sync:
                    self._send("sync", "GET", f"{DEVICE_PATH}?v={self.version}", None, self.cfg["booking_token"])
        changed |= self.fire_due_cues(t)
        return changed

    def _last_status_at(self):
        return getattr(self, "_status_at", 0.0)

    def _handle(self, kind, res, err):
        t = self.now()
        if err is not None:
            self.message = f"Can't reach XI Booking ({type(err).__name__}). Lights keep their last look."
            self._next_sync = t + RETRY_AFTER_ERROR
            self._pair_next = t + RETRY_AFTER_ERROR
            self._next_status = t + RETRY_AFTER_ERROR
            return True
        if res and res.get("unpaired"):
            self.message = "XI Booking no longer knows this PC. Connect it again from Settings."
            self.cfg["booking_token"] = ""
            self.state = "off"
            return True
        if kind == "pair_start":
            self._pair_key = res.get("key", "")
            self.pair_code = res.get("code", "")
            self.message = (f"Type {self.pair_code[:3]} {self.pair_code[3:]} on XI Booking → Lighting → Setup "
                            f"(good for {res.get('minutes', 15)} minutes).")
            self._pair_next = t + 3
            return True
        if kind == "pair_wait":
            st = res.get("state")
            if st == "connected" and res.get("token"):
                self.cfg["booking_token"] = res["token"]
                self.cfg["scenes_sent"] = False
                self.state = "paired"
                self.pair_code = ""
                self._pair_key = ""
                self.version = ""
                self._next_sync = 0
                self._status_dirty = True
                self.message = "Connected to XI Booking."
                return True
            if st == "expired":
                self.state = "off"
                self.pair_code = ""
                self.message = "The code ran out. Press Connect again for a new one."
                return True
            self._pair_next = t + 3
            return False
        self.last_ok = t
        if kind == "status":
            self._status_at = t
            self._status_dirty = False
            if self.cfg["booking_token"]:
                self.cfg["scenes_sent"] = True
            return False
        if kind == "sync":
            self._next_sync = t + max(1, float(res.get("pollSeconds", 10)))
            self.message = "Connected to XI Booking."
            if res.get("changed"):
                self.version = str(res.get("version", ""))
                self.payload = res
                self.cfg["link_cache"] = res
                self.apply(res)
                return True
        return False

    # ------------------------------------------------------------ applying XI Booking's state ----
    def apply(self, p, first=False):
        """Copy scenes and cues; in remote mode, make the lights match."""
        eng, cfg = self.engine, self.cfg
        cfg["scenes"] = [core.normalize_scene({"id": s.get("id"), "name": s.get("name"), "fade": s.get("fadeSeconds", 2),
                                               "looks": s.get("looks", {})}) for s in p.get("scenes", [])]
        claim = int(p.get("claim", 0) or 0)
        if claim > cfg["link_claim"]:
            cfg["link_claim"] = claim
            self.mode = "remote"
            self._status_dirty = True
        if self.mode != "remote":
            return
        scene = eng.scene(p.get("sceneId") or "")
        new_scene = scene is not None and (first or scene["id"] != cfg["current_scene"])
        fade = 0.0 if first else (scene["fade"] if new_scene else 0.3)
        overrides = p.get("overrides") or {}
        for i, z in enumerate(cfg["zones"]):
            want = overrides.get(z["id"]) or (scene["looks"].get(z["id"]) if scene else None)
            if want is not None:
                eng.set_look(i, want, fade)
        cfg["current_scene"] = scene["id"] if scene else ""
        cfg["master_level"] = core.clamp(float(p.get("master", 1.0)), 0, 1)
        cfg["area_levels"] = {str(k): core.clamp(float(v), 0, 1) for k, v in (p.get("areaLevels") or {}).items()}
        eng.blackout = bool(p.get("blackout"))
        self._status_dirty = True
        if self.on_change:
            self.on_change()

    def cues(self):
        p = self.payload or {}
        out = []
        for c in p.get("cues", []):
            at = _parse_time(c.get("at"))
            if at is not None and c.get("id"):
                out.append((at, c))
        return sorted(out, key=lambda x: x[0])

    def hold_until(self):
        return _parse_time((self.payload or {}).get("holdUntil"))

    def next_cue(self):
        t = self.now()
        hold = self.hold_until()
        for at, c in self.cues():
            if at > t and (hold is None or at >= hold):
                return at, c
        return None

    def fire_due_cues(self, t):
        """Cues whose time has come since the last check fire here, on this PC's clock."""
        since, self._cue_check = self._cue_check, t
        if self.state != "paired" or self.mode != "remote":
            return False
        hold = self.hold_until()
        fired = False
        for at, c in self.cues():
            if since < at <= t and c["id"] not in self.fired and (hold is None or at >= hold):
                self.fired.add(c["id"])
                if self.engine.apply_scene(c.get("sceneId", "")):
                    self.engine.blackout = False
                    fired = True
                    self._send("cue", "POST", DEVICE_PATH, {"cueFired": c["id"]}, self.cfg["booking_token"])
        if fired:
            self._status_dirty = True
            if self.payload:
                self.payload["overrides"] = {}
            if self.on_change:
                self.on_change()
        return fired

    # ------------------------------------------------------------ what this PC reports ----
    def status(self):
        eng, cfg = self.engine, self.cfg
        zones = []
        for z in cfg["zones"]:
            u = core.zone_universes(z)
            n = len(z["layout"])
            zones.append({
                "id": z["id"], "name": z["name"], "area": z["area"], "enabled": z["enabled"],
                "whiteOnly": core.is_white_only(z["layout"]),
                "fixtures": f"{z['rows'] * z['cols']} × {n} ch ({z['layout']})",
                "ip": z["ip"],
                "universes": core.fmt_port(u[0]) + (f" to {core.fmt_port(u[-1])}" if len(u) > 1 else ""),
                "box": eng.nodes.status(z["ip"]) if z["enabled"] else "unknown",
                "look": z["look"],
            })
        out = {
            "mode": self.mode,
            "appVersion": self.app_version,
            "fps": round(getattr(self, "fps", 0) or 0),
            "sceneId": cfg["current_scene"],
            "blackout": bool(eng.blackout),
            "zones": zones,
        }
        if not cfg["scenes_sent"]:
            out["localScenes"] = [{"id": s["id"], "name": s["name"], "fadeSeconds": s["fade"], "renterOk": s["renter_ok"],
                                   "looks": s["looks"]} for s in cfg["scenes"]]
        return out

    def summary(self):
        """One line for the status bar."""
        if self.state == "off":
            return "XI Booking: not connected"
        if self.state == "pairing":
            return f"XI Booking: waiting for code {self.pair_code[:3]} {self.pair_code[3:]}" if self.pair_code else "XI Booking: getting a code…"
        online = self.now() - self.last_ok < 60
        mode = "LOCAL (XI Booking changes wait)" if self.mode == "local" else "remote"
        return f"XI Booking: {'online' if online else 'offline, keeping last look'} · {mode}"


def link_selftest():
    """Pairing, applying XI Booking's state, local mode, take back, cues and the status report, without a network.
    Run by --selftest in CI."""
    import tempfile
    d = tempfile.mkdtemp()
    cfg = core.normalize_config({"media_folder": d, "zones": [
        dict(core.DEFAULT_ZONE, name="Main Array", ip="127.0.0.1", subnet=3, cols=35, rows=12, layout="L", row_per_universe=True, id="arr"),
        dict(core.DEFAULT_ZONE, name="Bar pars", area="Bar", ip="127.0.0.1", cols=6, layout="DRGB", id="bar"),
    ]})
    eng = core.Engine(cfg, d)
    eng.nodes.close()
    clock = [1000.0]
    link = Link(cfg, eng, now=lambda: clock[0])
    sent = []
    link._send = lambda kind, *args: sent.append((kind, args))

    # pairing
    link.start_pairing()
    assert link.state == "pairing" and sent[-1][0] == "pair_start"
    link._handle("pair_start", {"key": "k" * 32, "code": "123456", "minutes": 15}, None)
    assert link.pair_code == "123456" and "123 456" in link.message
    link._handle("pair_wait", {"state": "waiting", "code": "123456"}, None)
    assert link.state == "pairing"
    link._handle("pair_wait", {"state": "connected", "token": "t" * 40}, None)
    assert link.state == "paired" and cfg["booking_token"] == "t" * 40

    # status report: zones with ids, areas and looks; local scenes offered once
    cfg["scenes"] = [core.normalize_scene({"id": "loc", "name": "House"})]
    st = link.status()
    assert [z["id"] for z in st["zones"]] == ["arr", "bar"] and st["zones"][0]["whiteOnly"] and st["localScenes"][0]["name"] == "House"
    link._handle("status", {"ok": True}, None)
    assert "localScenes" not in link.status()

    # XI Booking's state is applied
    payload = {"changed": True, "version": "7.1", "pollSeconds": 1, "claim": 0, "sceneId": "s1",
               "scenes": [{"id": "s1", "name": "Show", "fadeSeconds": 0, "looks": {"bar": {"mode": "solid", "color": "#ff0000"}}}],
               "overrides": {"arr": {"mode": "pattern", "pattern": "Plasma"}}, "master": 0.8, "areaLevels": {"Bar": 0.5},
               "blackout": False, "holdUntil": None,
               "cues": [{"id": "c1", "at": "1970-01-01T00:16:50Z", "sceneId": "s2", "label": "Doors"}]}
    payload["scenes"].append({"id": "s2", "name": "Doors", "fadeSeconds": 0, "looks": {"bar": {"mode": "solid", "color": "#0000ff"}}})
    assert link._handle("sync", payload, None)
    assert cfg["current_scene"] == "s1" and cfg["zones"][1]["look"]["color"] == "#ff0000"
    assert cfg["zones"][0]["look"]["pattern"] == "Plasma" and cfg["master_level"] == 0.8 and cfg["area_levels"] == {"Bar": 0.5}
    assert link.version == "7.1" and cfg["link_cache"]["sceneId"] == "s1"

    # local mode: XI Booking's changes wait; Take back control (a higher claim) hands back
    link.go_local()
    link._handle("sync", dict(payload, version="8.1", sceneId="s2"), None)
    assert cfg["current_scene"] == "s1" and link.mode == "local"
    link._handle("sync", dict(payload, version="9.1", sceneId="s2", claim=1), None)
    assert link.mode == "remote" and cfg["current_scene"] == "s2" and cfg["zones"][1]["look"]["color"] == "#0000ff"

    # cues fire on this PC's clock (1010 s = 00:16:50), once, and tell XI Booking
    link.payload = dict(payload, version="9.1")
    cfg["current_scene"] = "s1"
    link._cue_check = 1000.0
    clock[0] = 1005.0
    assert not link.fire_due_cues(clock[0])
    clock[0] = 1011.0
    assert link.fire_due_cues(clock[0]) and cfg["current_scene"] == "s2"
    assert sent[-1][0] == "cue" and sent[-1][1][2] == {"cueFired": "c1"}
    assert not link.fire_due_cues(1012.0)
    link.payload["holdUntil"] = "1970-01-01T00:20:00Z"
    link.payload["cues"].append({"id": "c2", "at": "1970-01-01T00:17:00Z", "sceneId": "s1", "label": "Held"})
    assert not link.fire_due_cues(1021.0), "held cues don't fire"

    # a restart comes back from the saved state; an unknown key unpairs
    link2 = Link(cfg, eng, now=lambda: clock[0])
    assert link2.state == "paired" and link2.payload
    link2._handle("sync", {"unpaired": True}, None)
    assert link2.state == "off" and cfg["booking_token"] == ""
    print("link selftest ok")
