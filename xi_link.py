"""
XI Pattern Master — link to XI Booking (Lighting → Live on staff phones).

Pairing: Settings → Phone control → Connect asks XI Booking for a 6-digit code and shows it; someone types it on
Lighting → Setup; the PC then gets its own key (kept in xi_config.json as booking_token).

Once paired the PC only ever calls out (nothing is opened at the venue):
  GET  /api/public/lighting/device?v=<version>   what should be playing (scenes, live changes, dimmers, cues)
  POST /api/public/lighting/device                {"status": …} its zones and box health, or {"cueFired": id}
  GET  /api/public/lighting/media?file=<name>     a picture uploaded on Lighting → Live, saved into the media folder

Remote mode applies what XI Booking says. Any change made on this PC switches to Local mode, and XI Booking's
changes wait until someone presses Back to remote here or Take back control in XI Booking. Tonight's cues are
copied here and fire on this PC's clock, so they still fire if the internet drops. The last state is saved, so a
restart with no internet comes back the same.

The network calls run on one background thread; everything that touches the engine runs on the main (Tk) thread
through tick().
"""
import datetime
import hashlib
import json
import os
import re
import queue
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

import xi_beat
import xi_core as core
from xi_update import https_context

PAIR_PATH = "/api/public/lighting/pair"
DEVICE_PATH = "/api/public/lighting/device"
MEDIA_PATH = "/api/public/lighting/media"
MAX_MEDIA_BYTES = 25 * 1024 * 1024
DOWNLOAD_TIMEOUT = 120.0
DOWNLOAD_RETRY = 60.0
SAFE_FILE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$")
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
        self.update_request = ""   # latest Check for update id from XI Booking
        self.update_message = ""   # what the updater last said (shown on Lighting → Setup)
        self.update_at = ""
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
        self._want = {}                # file name -> sha256 still to download into the media folder
        self._retry_at = {}            # file name -> time a failed download is tried again
        self._sha_cache = {}           # path -> (mtime, size, sha256)
        if cfg["booking_token"]:
            self.state = "paired"
            if self.payload:
                self.apply(self.payload, first=True)
                self.want_media(self.payload.get("media"))
        threading.Thread(target=self._worker, daemon=True).start()

    # ------------------------------------------------------------ network (background thread) ----
    def _worker(self):
        while True:
            kind, args = self._jobs.get()
            try:
                self._results.put((kind, self._download(*args) if kind == "download" else self._call(*args), None))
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
            with urllib.request.urlopen(req, timeout=TIMEOUT, context=https_context()) as r:
                return json.loads(r.read().decode() or "{}")
        except urllib.error.HTTPError as e:
            if e.code == 401:
                return {"unpaired": True}
            raise

    def _download(self, name, sha):
        """Fetch one uploaded picture into the media folder (background thread). Checked against its SHA-256, written
        to a temporary name first, so a half-downloaded file never shows up in the playlist."""
        url = self.cfg["booking_url"] + MEDIA_PATH + "?file=" + urllib.parse.quote(name)
        req = urllib.request.Request(url, method="GET")
        req.add_header("User-Agent", f"XI-Pattern-Master/{self.app_version}")
        req.add_header("Authorization", f"Bearer {self.cfg['booking_token']}")
        with urllib.request.urlopen(req, timeout=DOWNLOAD_TIMEOUT, context=https_context()) as r:
            data = r.read(MAX_MEDIA_BYTES + 1)
        return self.save_media(name, sha, data)

    def save_media(self, name, sha, data):
        if len(data) > MAX_MEDIA_BYTES:
            raise ValueError("file too big")
        if hashlib.sha256(data).hexdigest() != sha:
            raise ValueError("file didn't match")
        folder = self.engine.media_dir()
        os.makedirs(folder, exist_ok=True)
        part = os.path.join(folder, "." + name + ".part")
        with open(part, "wb") as f:
            f.write(data)
        os.replace(part, os.path.join(folder, name))
        return {"file": name}

    def _file_sha(self, path):
        try:
            st = os.stat(path)
        except OSError:
            return None
        hit = self._sha_cache.get(path)
        if hit and hit[0] == st.st_mtime and hit[1] == st.st_size:
            return hit[2]
        h = hashlib.sha256()
        with open(path, "rb") as f:
            for block in iter(lambda: f.read(1 << 20), b""):
                h.update(block)
        self._sha_cache[path] = (st.st_mtime, st.st_size, h.hexdigest())
        return self._sha_cache[path][2]

    def want_media(self, items):
        """XI Booking's list of uploaded pictures: anything missing (or different) here is queued for download."""
        folder = self.engine.media_dir()
        for it in items or []:
            if not isinstance(it, dict):
                continue
            name, sha = str(it.get("file") or ""), str(it.get("sha256") or "").lower()
            ext = os.path.splitext(name)[1].lower()
            if not SAFE_FILE.match(name) or ext not in core.IMAGE_EXT | core.VIDEO_EXT or not re.fullmatch(r"[0-9a-f]{64}", sha):
                continue
            if int(it.get("size") or 0) > MAX_MEDIA_BYTES:
                continue
            if self._file_sha(os.path.join(folder, name)) != sha:
                self._want[name] = sha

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
                else:
                    due = [n for n in self._want if self._retry_at.get(n, 0) <= t]
                    if due:
                        self._downloading = due[0]
                        self._send("download", due[0], self._want[due[0]])
        changed |= self.fire_due_cues(t)
        return changed

    def _last_status_at(self):
        return getattr(self, "_status_at", 0.0)

    def _handle(self, kind, res, err):
        t = self.now()
        if kind == "download":
            if err is None and res:
                name = res.get("file")
                self._want.pop(name, None)
                self._retry_at.pop(name, None)
                self.engine.rescan()
                self._status_dirty = True
                return True
            # Failed: try that file again in a minute; the rest of the link carries on.
            self._retry_at[getattr(self, "_downloading", "")] = t + DOWNLOAD_RETRY
            return False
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
                uc = res.get("updateCheck")
                # Check for update (Lighting → Setup): honoured in local mode too; the app runs it (App.link_tick)
                self.update_request = str(uc.get("id", ""))[:60] if isinstance(uc, dict) else ""
                self.version = str(res.get("version", ""))
                self.payload = res
                self.cfg["link_cache"] = res
                self.apply(res)
                self.want_media(res.get("media"))
                return True
        return False

    # ------------------------------------------------------------ applying XI Booking's state ----
    def apply(self, p, first=False):
        """Copy scenes and cues; in remote mode, make the lights match."""
        eng, cfg = self.engine, self.cfg
        cfg["scenes"] = [core.normalize_scene({"id": s.get("id"), "name": s.get("name"), "fade": s.get("fadeSeconds", 2),
                                               "looks": s.get("looks", {}), "beat": s.get("beat")}) for s in p.get("scenes", [])]
        if "groups" in p:
            self.apply_groups(p.get("groups") or [])
        self.apply_setup(p)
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
        if "beat" in p:
            eng.beat = xi_beat.normalize_beat(p.get("beat"))
        self._status_dirty = True
        if self.on_change:
            self.on_change()

    def apply_groups(self, groups):
        """Lights added on XI Booking (Lighting → Lights) become zones here: added, changed and removed to match.
        Zones made by hand on this PC (the main array) are left alone. A zone keeps its look across changes."""
        cfg, eng = self.cfg, self.engine
        want = {}
        for g in groups if isinstance(groups, list) else []:
            if not isinstance(g, dict) or not isinstance(g.get("id"), str) or not g["id"]:
                continue
            try:
                net, sub, uni = core.split_port(int(g.get("port", 0)))
                want[g["id"]] = {
                    "id": g["id"], "source": "booking", "enabled": True,
                    "name": str(g.get("name") or "Lights")[:60], "area": str(g.get("area") or "")[:40],
                    "ip": str(g.get("ip") or ""), "net": net, "subnet": sub, "universe": uni,
                    "start_channel": int(g.get("start", 1)),
                    # a pixel bar of 8 sections is 8 pixels wide per light (Dec 17)
                    "cols": int(g.get("count", 1)) * core.channel_sections(core.normalize_channels(g.get("channels") or [])),
                    "rows": 1,
                    "flip_x": bool(g.get("reverse")), "channels": g.get("channels") or [], "spots": g.get("spots") or {},
                }
            except (TypeError, ValueError):
                continue
        zones, changed = [], False
        for z in cfg["zones"]:
            if z.get("source") == "booking" and z["id"] not in want:
                eng.fades.pop(z["id"], None)
                changed = True
                continue
            if z["id"] in want:
                before = dict(z)
                z.update(core.normalize_zone(dict(z, **want.pop(z["id"]))))
                changed = changed or before != z
            zones.append(z)
        for g in want.values():
            zones.append(core.normalize_zone(dict(core.DEFAULT_ZONE, look=dict(core.DEFAULT_LOOK, mode="off"), **g)))
            changed = True
        if changed:
            cfg["zones"] = zones
            eng.test_zone = None
            self._status_dirty = True

    def apply_setup(self, p):
        """Lights → Test and the aim pad work in local mode too: they're for setting up, not the show."""
        eng = self.engine
        t = p.get("test")
        if isinstance(t, dict) and t.get("zone"):
            if not eng.remote_test or eng.remote_test.get("id") != t.get("id"):
                now = eng.clock()

                def opt_int(v):
                    try:
                        return int(v) if v is not None and int(v) >= 0 else None
                    except (TypeError, ValueError):
                        return None
                eng.remote_test = {"zone": t["zone"], "id": t.get("id"), "start": now, "until": now + float(t.get("secondsLeft", 0)),
                                   "light": opt_int(t.get("light")), "channel": opt_int(t.get("channel"))}
        else:
            eng.remote_test = None
        a = p.get("aiming")
        if isinstance(a, dict) and a.get("zone"):
            try:
                eng.remote_aim = {"zone": a["zone"], "light": int(a.get("light", -1)), "pan": core.clamp(float(a["pan"]), 0, 1),
                                  "tilt": core.clamp(float(a["tilt"]), 0, 1), "until": eng.clock() + float(a.get("secondsLeft", 0))}
            except (TypeError, ValueError, KeyError):
                eng.remote_aim = None
        else:
            eng.remote_aim = None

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
                "rows": z["rows"], "cols": z["cols"],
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
            # each box once: health, its own name, the universes its outputs are set to, two senders (Dec 17)
            "boxes": [eng.nodes.box_report(ip) for ip in dict.fromkeys(z["ip"] for z in cfg["zones"] if z["enabled"] and z["ip"])][:32],
            "media": [os.path.basename(p) for p in core.scan_media(eng.media_dir())][:300],
            "beat": eng.beat_tracker.status(),
            "update": {"checkId": cfg.get("update_check_done", ""), "message": self.update_message[:200],
                       "at": self.update_at},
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

    # the status report carries each zone's grid and the media folder's files
    st = link.status()
    assert st["zones"][0]["rows"] == 12 and st["zones"][0]["cols"] == 35 and st["media"] == []

    # pictures uploaded on Live are downloaded (checked against their SHA-256) and picked up by the playlist
    import hashlib as _h
    import cv2 as _cv2
    import numpy as _np
    ok, png = _cv2.imencode(".png", _np.full((24, 70, 3), 200, _np.uint8))
    png = png.tobytes()
    sha = _h.sha256(png).hexdigest()
    link.want_media([{"file": "flyer-1a2b3c4d.png", "sha256": sha, "size": len(png)},
                     {"file": "../evil.png", "sha256": sha, "size": 1}, {"file": "x.exe", "sha256": sha, "size": 1}])
    assert list(link._want) == ["flyer-1a2b3c4d.png"], "unsafe names and types are refused"
    sent.clear()
    link._busy = False
    link._next_status = clock[0] + 99
    link._next_sync = clock[0] + 99
    link.tick()
    assert sent and sent[-1][0] == "download" and sent[-1][1][0] == "flyer-1a2b3c4d.png"
    try:
        link.save_media("flyer-1a2b3c4d.png", sha, png + b"x")
        raise AssertionError("a changed file must be refused")
    except ValueError:
        pass
    assert link._handle("download", link.save_media("flyer-1a2b3c4d.png", sha, png), None)
    assert not link._want and any(p.endswith("flyer-1a2b3c4d.png") for p in eng.playlist)
    assert link.status()["media"] == ["flyer-1a2b3c4d.png"]
    link.want_media([{"file": "flyer-1a2b3c4d.png", "sha256": sha, "size": len(png)}])
    assert not link._want, "a file already here isn't downloaded again"
    link._downloading = "other.png"
    link._want["other.png"] = sha
    assert not link._handle("download", None, IOError("offline")) and link._retry_at["other.png"] > clock[0]
    link._want.clear()

    # light groups from XI Booking become zones; removed ones go; the main array is untouched
    eng.clock = lambda: clock[0]
    grp = {"id": "gabc", "name": "Pars", "area": "VIP", "ip": "127.0.0.1", "port": 48, "start": 10, "count": 3, "reverse": True,
           "channels": [{"job": "red"}, {"job": "green"}, {"job": "blue"}], "spots": {}}
    beat = {"on": True, "low": 20, "high": 90, "bar": False, "areas": []}
    link._handle("sync", dict(payload, version="10.1", groups=[grp], beat=beat,
                              test={"zone": "gabc", "id": "t1", "secondsLeft": 20},
                              aiming={"zone": "gabc", "light": -1, "pan": 0.2, "tilt": 0.3, "secondsLeft": 60}), None)
    gz = next(z for z in cfg["zones"] if z["id"] == "gabc")
    assert gz["source"] == "booking" and gz["layout"] == "RGB" and gz["subnet"] == 3 and gz["start_channel"] == 10
    assert gz["flip_x"] and gz["look"]["mode"] == "off" and gz["cols"] == 3
    assert eng.remote_test["zone"] == "gabc" and eng.remote_test["until"] == clock[0] + 20
    assert eng.remote_test["light"] is None and eng.remote_test["channel"] is None, "plain Test: each light in turn"
    assert eng.remote_aim["pan"] == 0.2 and eng.beat == beat
    # Find and check: blink light 2, then its 3rd channel alone (a new id each step)
    link._handle("sync", dict(payload, version="10.2", groups=[grp], test={"zone": "gabc", "id": "t2", "secondsLeft": 120, "light": 1, "channel": None}), None)
    assert (eng.remote_test["light"], eng.remote_test["channel"]) == (1, None)
    link._handle("sync", dict(payload, version="10.3", groups=[grp], test={"zone": "gabc", "id": "t3", "secondsLeft": 120, "light": 1, "channel": 2}), None)
    assert (eng.remote_test["light"], eng.remote_test["channel"]) == (1, 2)
    st = link.status()
    assert isinstance(st["boxes"], list) and all({"ip", "health", "name", "outputs", "merging"} <= set(b) for b in st["boxes"]), st["boxes"]
    assert st["beat"] == {"heard": False, "bpm": 0, "deck": 0} and any(z["id"] == "gabc" for z in st["zones"])
    eng.set_look(cfg["zones"].index(gz), {"mode": "solid", "color": "#00ff00"})
    link._handle("sync", dict(payload, version="11.1", groups=[dict(grp, count=4, name="Pars 2")], beat=beat), None)
    gz = next(z for z in cfg["zones"] if z["id"] == "gabc")
    assert gz["cols"] == 4 and gz["name"] == "Pars 2" and gz["look"]["color"] == "#00ff00", "a change keeps the look"
    assert eng.remote_test is None and eng.remote_aim is None
    link._handle("sync", dict(payload, version="12.1", groups=[]), None)
    assert [z["id"] for z in cfg["zones"]] == ["arr", "bar"]
    eng.clock = time.time

    # a restart comes back from the saved state; an unknown key unpairs
    link2 = Link(cfg, eng, now=lambda: clock[0])
    assert link2.state == "paired" and link2.payload
    link2._handle("sync", {"unpaired": True}, None)
    assert link2.state == "off" and cfg["booking_token"] == ""
    # Check for update from XI Booking: picked up from a sync in any mode, reported back in the status
    link.mode = "local"
    link._handle("sync", {"changed": True, "version": "u1", "updateCheck": {"id": "req-1", "at": "2026-12-15T22:00:00Z"}}, None)
    assert link.update_request == "req-1", link.update_request
    cfg["update_check_done"] = "req-1"
    link.update_message = "Up to date (checked 14:20)."
    up = link.status()["update"]
    assert up["checkId"] == "req-1" and up["message"].startswith("Up to date"), up
    link._handle("sync", {"changed": True, "version": "u2"}, None)
    assert link.update_request == ""
    print("link selftest ok")
