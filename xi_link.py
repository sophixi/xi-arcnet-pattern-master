"""
XI Pattern Master — link to XI Booking (Lighting → Live on staff phones).

Pairing: Settings → Phone control → Connect asks XI Booking for a 6-digit code and shows it; someone types it on
Lighting → Setup; the PC then gets its own key (kept in xi_config.json as booking_token).

Once paired the PC only ever calls out (nothing is opened at the venue):
  GET  /api/public/lighting/device?v=<version>   what should be playing (scenes, live changes, dimmers, cues)
  POST /api/public/lighting/device                {"status": …} its zones and box health, or {"cueFired": id}
                                                  (or {"localChange"}, {"applied"}); its status also lists the zone and
                                                  settings changes from Boxes & zones it has made
  GET  /api/public/lighting/media?file=<name>     a picture uploaded on Lighting → Live, saved into the media folder

Remote mode applies what XI Booking says. Any change made on this PC switches to Local mode, and XI Booking's
changes wait until someone presses Back to remote here or Take back control in XI Booking. Tonight's cues are
copied here and fire on this PC's clock, so they still fire if the internet drops. The last state is saved, so a
restart with no internet comes back the same.

Instant updates (Dec 18, xi_push.py): when XI Booking's sync carries `push`, a websocket to the push service tells
this PC the moment something changes, and the sync runs straight away instead of at the next poll. Right after
applying a version it POSTs {"applied": …}, so the phone shows "On the lights". Polling stays underneath.

The network calls run on two background threads (syncs and "applied" on a fast one, so a slow status report or
download never holds up a tap); everything that touches the engine runs on the main (Tk) thread through tick().
"""
import base64
import datetime
import email.utils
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
import xi_push
from xi_update import https_context

PAIR_PATH = "/api/public/lighting/pair"
DEVICE_PATH = "/api/public/lighting/device"
MEDIA_PATH = "/api/public/lighting/media"
PUSH_AUTH_PATH = "/api/public/lighting/push-auth"
PUSH_RECHECK = 0.3        # a fetch that came back older than the pushed version is tried again this soon
PUSH_RECHECK_FOR = 3.0
MAX_MEDIA_BYTES = 25 * 1024 * 1024
DOWNLOAD_TIMEOUT = 120.0
DOWNLOAD_RETRY = 60.0
SAFE_FILE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$")
STATUS_EVERY = 30.0
ADDRESSES_EVERY = 30.0    # how often this PC's own network addresses are looked up, for XI Booking
RETRY_AFTER_ERROR = 15.0
MAX_REPORT_TRIES = 20     # XI Booking answered with an error this often: give that report up
MAX_REPORTS = 50
CLOCK_OFF = 5.0           # this PC's clock is trusted for cues when it's within this many seconds of XI Booking's
TIMEOUT = 8.0


# What this version can do, for XI Booking to say "update the lighting PC first" instead of trying (Dec 28).
KNOWS = ["timeline", "wide", "lights", "flash", "autopilot", "channels", "handover"]
FAST = ("applied", "channels")  # reports that go on the fast thread; one that's lost isn't sent again
CHANNELS_EVERY = 0.5


def _iso_now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def _version_int(v):
    try:
        return int(str(v or "0").split(".")[0] or 0)
    except ValueError:
        return 0


def _parse_time(s):
    try:
        return datetime.datetime.fromisoformat(str(s).replace("Z", "+00:00")).timestamp()
    except (TypeError, ValueError):
        return None


class Link:
    def __init__(self, cfg, engine, app_version="dev", now=time.time, mono=None):
        self.cfg = cfg
        self.engine = engine
        self.update_request = ""   # latest Check for update id from XI Booking
        self.update_message = ""   # what the updater last said (shown on Lighting → Setup)
        self.update_at = ""
        self.scan_request = ""     # latest Find boxes id from XI Booking (Lighting → Lights)
        self._scan_started = ""
        self.scan_result = None    # what the last search found, sent with every status report
        self.app_version = app_version
        self.now = now                 # this PC's clock, for cues
        # for waiting and retrying: never jumps when Windows corrects the clock (tests pass one clock for both)
        self.mono = mono or (time.monotonic if now is time.time else now)
        self._server_clock = None      # (XI Booking's time, our mono() at that moment), from its last answer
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
        self.last_ok = -1e9
        self.fired = set()
        self._cue_check = now()        # cues before start-up never fire late
        self._cue_mono = self.mono()
        self.on_change = None          # app hook: refresh screens after XI Booking changed something
        self.on_setup = None           # app hook: XI Booking changed zones or settings (in local mode too)
        self.addresses = []            # this PC's IPv4 addresses (looked up off the main thread)
        self._addresses_next = -1e9
        self._want = {}                # file name -> sha256 still to download into the media folder
        self._retry_at = {}            # file name -> time a failed download is tried again
        self._sha_cache = {}           # path -> (mtime, size, sha256)
        self._fast_jobs = queue.Queue()  # syncs and "applied": never stuck behind a status report or a download
        self._sync_lock = threading.Lock()
        self._sync_busy = False
        self._sync_again = False
        self._push_v = 0                  # newest version the push service announced
        self._push_until = 0.0
        self.applied_version = 0
        self.local_url = ""               # the local backup page's address (xi_local.py), for the status report
        self._local_seq = 0
        # Cues fired and taps on the local page that XI Booking hasn't recorded yet, oldest first. Until it has them
        # all, its state is older than what's on the lights, so nothing it sends is applied.
        self._reports = []
        self._report_n = 0                # how many there have been
        self._sync_report_n = 0           # ... when the sync that's out was asked for
        self._channels_out = False        # a live channel report is on its way
        self._channels_next = 0.0
        self._channels_seq = int(now())   # goes up with every report, also after a restart
        self._pilot_scene = ""            # what Autopilot was on, to report the next one
        self.push = xi_push.Push(self._push_auth, self._push_wake)
        if cfg["booking_token"]:
            self.state = "paired"
            if self.payload:
                for k in ("test", "aiming", "flash", "watch"):  # what someone was holding or looking at, and setting-up steps from before the restart are over
                    self.payload.pop(k, None)
                self.apply(self.payload, first=True)
                self.want_media(self.payload.get("media"))
                self.push.configure(self.payload.get("push"))
        threading.Thread(target=self._worker, args=(self._jobs,), daemon=True).start()
        threading.Thread(target=self._worker, args=(self._fast_jobs,), daemon=True).start()

    # ------------------------------------------------------------ network (background thread) ----
    def _worker(self, jobs):
        while True:
            kind, args = jobs.get()
            try:
                if kind in ("applied", "local") and len(args) > 2 and isinstance(args[2], dict):
                    args[2]["sentAt"] = _iso_now()  # this PC's clock when it went, so XI Booking can line up the clocks
                self._results.put((kind, self._download(*args) if kind == "download" else self._call(*args), None))
            except Exception as e:  # network down, server error: reported, retried later
                self._results.put((kind, None, e))

    # ------------------------------------------------------------ instant updates (push thread) ----
    def _push_auth(self, socket_id, channel):
        """The push service asks this PC to prove it may hear its venue's channel: XI Booking signs it."""
        res = self._call("POST", PUSH_AUTH_PATH, {"socket_id": socket_id, "channel_name": channel}, self.cfg["booking_token"])
        if not isinstance(res, dict) or not res.get("auth"):
            raise PermissionError("XI Booking didn't sign the channel")
        return str(res["auth"])

    def _push_wake(self, v):
        """A change in XI Booking: sync now, from this thread, without waiting for the next tick."""
        if v <= self._state_version():
            return
        self._push_v = max(self._push_v, v)
        self._push_until = self.mono() + PUSH_RECHECK_FOR
        self._start_sync(from_push=True)

    def _state_version(self):
        try:
            return int(str(self.version).split(".")[0] or 0)
        except ValueError:
            return 0

    def _start_sync(self, from_push=False):
        with self._sync_lock:
            if self._sync_busy:
                self._sync_again = self._sync_again or from_push
                return False
            if self.state != "paired" or not self.cfg["booking_token"] or self._reports:
                return False
            self._sync_busy = True
            self._sync_report_n = self._report_n
        self._fast_jobs.put(("sync", ("GET", f"{DEVICE_PATH}?v={self.version}", None, self.cfg["booking_token"])))
        return True

    def _call(self, method, path, body=None, token=""):
        url = self.cfg["booking_url"] + path
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(url, data=data, method=method)
        req.add_header("Content-Type", "application/json")
        req.add_header("User-Agent", f"XI-Pattern-Master/{self.app_version}")
        if token:
            req.add_header("Authorization", f"Bearer {token}")
        asked = self.mono()
        try:
            with urllib.request.urlopen(req, timeout=TIMEOUT, context=https_context()) as r:
                self._hear_clock(r.headers, asked)
                return json.loads(r.read().decode() or "{}")
        except urllib.error.HTTPError as e:
            if e.code == 401:
                return {"unpaired": True}
            raise

    def _hear_clock(self, headers, asked):
        """Every answer carries XI Booking's time: cues fire by it when this PC's clock is wrong (it was 73 minutes
        slow on Dec 25)."""
        if headers.get("Age"):
            return  # a stored copy: its time is old
        try:
            at = email.utils.parsedate_to_datetime(headers.get("Date") or "").timestamp()
        except (TypeError, ValueError):
            return
        self._server_clock = (at + 0.5, (asked + self.mono()) / 2)  # the header is in whole seconds

    def clock_error(self):
        """Seconds this PC's clock is ahead of XI Booking's (negative = slow); 0 when not known."""
        c = self._server_clock
        return self.now() - (c[0] + self.mono() - c[1]) if c else 0.0

    def cue_now(self, t=None):
        """The time cues go by: this PC's clock, or XI Booking's when they disagree."""
        t = self.now() if t is None else t
        off = self.clock_error()
        return t - off if abs(off) > CLOCK_OFF else t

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
        want = {}
        for it in items or []:
            if not isinstance(it, dict):
                continue
            name, sha = str(it.get("file") or ""), str(it.get("sha256") or "").lower()
            ext = os.path.splitext(name)[1].lower()
            if not SAFE_FILE.match(name) or ext not in core.IMAGE_EXT | core.VIDEO_EXT or not re.fullmatch(r"[0-9a-f]{64}", sha):
                continue
            try:
                if int(it.get("size") or 0) > MAX_MEDIA_BYTES:
                    continue
            except (TypeError, ValueError):
                continue
            if self._file_sha(os.path.join(folder, name)) != sha:
                want[name] = sha
        self._want = want  # one deleted in XI Booking since is no longer asked for

    def _send(self, kind, *args):
        if kind in FAST:
            self._fast_jobs.put((kind, args))
            return
        self._busy = True
        self._jobs.put((kind, args))

    # ------------------------------------------------------------ pairing ----
    def start_pairing(self):
        self.state = "pairing"
        self.pair_code = ""
        self._pair_key = ""
        self._pair_next = self.mono() + RETRY_AFTER_ERROR
        self.message = "Asking XI Booking for a code…"
        self._send("pair_start", "POST", PAIR_PATH, {})

    def cancel_pairing(self):
        self.state = "paired" if self.cfg["booking_token"] else "off"
        self.pair_code = ""
        self.message = ""

    def unpair(self):
        self.push.stop()
        self.cfg["booking_token"] = ""
        self.cfg["link_cache"] = {}
        self.cfg["scenes_sent"] = False
        self.payload = None
        self.engine.set_autopilot(None)
        self.engine.handed_over, self.engine.flash, self.engine.watch = False, None, None
        self._reports.clear()
        self.state = "off"
        self.message = "Not connected to XI Booking."

    # ------------------------------------------------------------ local / remote ----
    def go_local(self):
        """Someone changed something on this PC: stop applying XI Booking's changes until handed back."""
        if self.state == "paired" and self.mode != "local":
            self.mode = "local"
            self.engine.set_autopilot(None)
            self.engine.flash = None
            self._status_dirty = True

    def go_remote(self):
        self.mode = "remote"
        self._status_dirty = True
        if self.payload:
            for k in ("flash", "watch"):  # long over
                self.payload.pop(k, None)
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
            if kind == "sync":
                with self._sync_lock:
                    self._sync_busy = False
                    again, self._sync_again = self._sync_again, False
                if again:
                    self._next_sync = 0  # a push came in while that sync was out: ask again straight away
            elif kind == "channels":
                self._channels_out = False
            elif kind != "applied":
                self._busy = False
            if kind == "sync" and err is None and (self._reports or self._sync_report_n != self._report_n):
                # asked for before a cue or a tap that's on the lights now: applying it would undo that
                self._next_sync = 0
            else:
                changed |= self._handle(kind, res, err)
            if kind == "sync" and self._next_sync == 0:
                self._start_sync(from_push=True)
        self._run_scan()
        t = self.mono()
        if self.state == "paired" and t >= self._addresses_next:
            self._addresses_next = t + ADDRESSES_EVERY
            threading.Thread(target=self._look_up_addresses, daemon=True).start()
        if not self._busy:
            if self.state == "pairing" and not self._pair_key and t >= self._pair_next:
                self.start_pairing()  # no answer the last time
            elif self.state == "pairing" and self._pair_key and t >= self._pair_next:
                self._send("pair_wait", "GET", f"{PAIR_PATH}?key={self._pair_key}")
            elif self.state == "paired":
                if self._reports and t >= self._reports[0]["next"]:
                    r = self._reports[0]
                    r["next"] = t + RETRY_AFTER_ERROR
                    self._send(r["kind"], "POST", DEVICE_PATH, dict(r["body"]), self.cfg["booking_token"])
                elif t >= self._next_status and (self._status_dirty or t - self._last_status_at() >= STATUS_EVERY):
                    self._next_status = t + 2
                    self._status_dirty = False  # anything that changes from here on goes in the next report
                    self._send("status", "POST", DEVICE_PATH, {"status": self.status()}, self.cfg["booking_token"])
                else:
                    due = [n for n in self._want if self._retry_at.get(n, 0) <= t]
                    if due:
                        self._downloading = due[0]
                        self._send("download", due[0], self._want[due[0]])
        if self.state == "paired" and t >= self._next_sync and not self._reports:
            self._start_sync()
        if self.state == "paired":
            self._send_channels(t)
        changed |= self.fire_due_cues(self.cue_now())
        on = self.engine.autopilot_scene()
        if on != self._pilot_scene:
            self._pilot_scene = on
            self._status_dirty = True
            changed = True
        return changed

    def _send_channels(self, t):
        """The live channel view: twice a second, what went out since the last time."""
        eng = self.engine
        if eng.watch and eng.watch_frames and t >= self._channels_next and not self._channels_out:
            self._channels_next = t + CHANNELS_EVERY
            self._channels_out = True
            self._channels_seq += 1
            frames, eng.watch_frames = eng.watch_frames, []
            self._send("channels", "POST", DEVICE_PATH, {"channels": {
                "ip": eng.watch["ip"], "port": eng.watch["port"], "seq": self._channels_seq,
                "frames": [base64.b64encode(f).decode() for f in frames]}}, self.cfg["booking_token"])

    def _run_scan(self):
        """Find boxes: once per request, in local mode too (it only asks who's there, the lights don't change)."""
        if self.scan_request and self.scan_request != self._scan_started:
            self._scan_started = self.scan_request
            self.engine.nodes.start_scan(self.scan_request, self.engine.poll_ips())
        done = self.engine.nodes.scan_tick()
        if done:
            self.scan_result = {**done, "at": _iso_now()}
            self._status_dirty = True
            self._next_status = 0  # someone is waiting for the answer

    def _look_up_addresses(self):
        got = core.local_addresses()
        if got != self.addresses:
            self.addresses = got
            self._status_dirty = True

    def _last_status_at(self):
        return getattr(self, "_status_at", 0.0)

    def _report(self, kind, body, change=None):
        """Something happened here that XI Booking must record before its state counts again."""
        self._reports.append({"kind": kind, "body": body, "next": 0, "tries": 0, "change": change})
        self._reports = self._reports[-MAX_REPORTS:]
        self._report_n += 1

    def _reported(self, err):
        """XI Booking's answer to the oldest report."""
        if not self._reports:
            return
        r = self._reports[0]
        if err is not None:
            answered = isinstance(err, urllib.error.HTTPError)
            r["tries"] += 1 if answered else 0
            if r["kind"] == "cue":
                # Too late for "it fired just now". Sent again as a change made here at that moment, so XI Booking
                # keeps it in order with anything changed since.
                r["kind"], r["body"] = "local", {"localChange": r["change"]}
            if not (answered and 400 <= err.code < 500) and r["tries"] < MAX_REPORT_TRIES:
                return  # no internet, or XI Booking is having trouble: tried again
        # recorded (or XI Booking knew of something newer, or can't take it): on to the next
        self._reports.pop(0)
        if not self._reports:
            self._next_sync = 0  # its state is the truth again

    def _handle(self, kind, res, err):
        t = self.mono()
        if kind in FAST:
            return False  # best effort: the next status report carries the same
        if self.state == "off" or (kind in ("pair_start", "pair_wait") and self.state != "pairing"):
            return False  # an answer to something asked before Disconnect or Cancel
        if kind in ("local", "cue") and not (err is None and isinstance(res, dict) and res.get("unpaired")):
            self._reported(err)
            return False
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
            if kind == "status":
                self._status_dirty = True
            return True
        if res and res.get("unpaired"):
            self.message = "XI Booking no longer knows this PC. Connect it again from Settings."
            self.push.stop()
            self._reports.clear()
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
                self.applied_version = 0  # another venue's count starts over
                self._push_v = 0
                self._reports.clear()
                self._next_sync = 0
                self._status_dirty = True
                self.message = "Connected to XI Booking."
                return True
            if st == "expired":
                self.cancel_pairing()  # still connected with the old key, when there is one
                self.message = "The code ran out. Press Connect again for a new one."
                return True
            self._pair_next = t + 3
            return False
        self.last_ok = t
        if kind == "status":
            self._status_at = t
            if self.cfg["booking_token"]:
                self.cfg["scenes_sent"] = True
            return False
        if kind == "sync":
            self._next_sync = t + max(1, float(res.get("pollSeconds", 10)))
            self.message = "Connected to XI Booking."
            if res.get("changed"):
                self.push.configure(res.get("push"))
                uc = res.get("updateCheck")
                # Check for update (Lighting → Setup): honoured in local mode too; the app runs it (App.link_tick)
                self.update_request = str(uc.get("id", ""))[:60] if isinstance(uc, dict) else ""
                fb = res.get("findBoxes")
                self.scan_request = str(fb.get("id", ""))[:60] if isinstance(fb, dict) else ""
                self.version = str(res.get("version", ""))
                self.payload = res
                self.cfg["link_cache"] = res
                self.apply(res)
                self.want_media(res.get("media"))
            if self._push_v > self._state_version() and t < self._push_until:
                self._next_sync = t + PUSH_RECHECK  # pushed before XI Booking's write was visible: look again shortly
            return bool(res.get("changed"))
        return False

    # ------------------------------------------------------------ applying XI Booking's state ----
    def apply(self, p, first=False):
        """Copy scenes and cues; in remote mode, make the lights match."""
        eng, cfg = self.engine, self.cfg
        cfg["scenes"] = [core.normalize_scene({"id": s.get("id"), "name": s.get("name"), "fade": s.get("fadeSeconds", 2),
                                               "looks": s.get("looks", {}), "beat": s.get("beat")}) for s in p.get("scenes", [])]
        if "groups" in p:
            self.apply_groups(p.get("groups") or [])
        if isinstance(p.get("setup"), dict):
            self.apply_zone_setup(p["setup"])
        self.apply_setup(p)
        eng.handed_over = p.get("handedOver") is True  # in local mode too: two senders would fight
        if isinstance(p.get("venue"), dict):
            maps = core.venue_maps(p["venue"], cfg["zones"])
            if maps != eng.venue:
                eng.venue = maps
        self._apply_moment(p)
        claim = int(p.get("claim", 0) or 0)
        if claim > cfg["link_claim"]:
            cfg["link_claim"] = claim
            self.mode = "remote"
            self._status_dirty = True
        if self.mode != "remote":
            eng.flash = None
            return
        self._quick_before, self._quick_name = {}, None  # XI Booking's state is the truth again
        overrides = p.get("overrides") or {}
        beat = xi_beat.normalize_beat(p.get("beat")) if "beat" in p else None
        try:
            eng.set_autopilot(p.get("autopilot"), overrides.keys(), beat)
        except (TypeError, ValueError, AttributeError):
            eng.set_autopilot(None)
        scene = eng.scene(eng.autopilot_scene() or p.get("sceneId") or "")
        new_scene = scene is not None and (first or scene["id"] != cfg["current_scene"])
        scene_fade = scene["fade"] if scene else 0.0
        if p.get("sceneFade") is not None and not eng.autopilot:  # Snap on the phone's scene grid (Dec 18)
            try:
                scene_fade = core.clamp(float(p["sceneFade"]), 0, 10)
            except (TypeError, ValueError):
                pass
        fade = 0.0 if first else (scene_fade if new_scene else 0.3)
        if new_scene:
            eng.scene_start = eng.timeline_start()
        for i, z in enumerate(cfg["zones"]):
            if overrides.get(z["id"]):
                eng.set_look(i, overrides[z["id"]], fade)
            elif scene and z["id"] in scene["looks"]:
                eng.set_look(i, scene["looks"][z["id"]], fade, eng.scene_start)  # an area that comes back joins in
        cfg["current_scene"] = scene["id"] if scene else ""
        cfg["master_level"] = core.clamp(float(p.get("master", 1.0)), 0, 1)
        cfg["area_levels"] = {str(k): core.clamp(float(v), 0, 1) for k, v in (p.get("areaLevels") or {}).items()}
        eng.blackout = bool(p.get("blackout"))
        if beat:
            eng.beat = dict(scene["beat"]) if eng.autopilot and scene["beat"] else beat
        self._status_dirty = True
        v = _version_int(p.get("version"))
        if not first and v > self.applied_version and self.cfg["booking_token"]:
            # straight away, on the fast thread: the phone's "Sending…" becomes "On the lights"
            self.applied_version = v
            self._send("applied", "POST", DEVICE_PATH, {"applied": {"version": v, "at": _iso_now()}}, self.cfg["booking_token"])
        if self.on_change:
            self.on_change()

    def _apply_moment(self, p):
        """Things that run out by themselves: the board's Flash and the live channel view."""
        eng = self.engine

        def until(what):
            return eng.mono() + core.clamp(float(what.get("secondsLeft", 0)), 0, 120)
        eng.flash = eng.watch = None
        try:
            fl, w = p.get("flash"), p.get("watch")
            if isinstance(fl, dict) and isinstance(fl.get("zones"), dict):
                eng.flash = {"zones": {str(z): [int(n) for n in on] if isinstance(on, list) else None
                                       for z, on in fl["zones"].items()}, "until": until(fl)}
            if isinstance(w, dict):
                eng.watch = {"ip": str(w["ip"]), "port": int(w["port"]), "until": until(w)}
        except (TypeError, ValueError, KeyError):
            pass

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
                    "map": g.get("map"),
                }
            except (TypeError, ValueError):
                continue
        zones, changed = [], False
        for z in cfg["zones"]:
            if z.get("source") == "booking" and z["id"] not in want:
                eng.forget_zone(z["id"])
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

    def apply_zone_setup(self, setup):
        """Boxes & zones on a phone (Dec 28). This PC keeps the zones and settings; XI Booking sends changes, each with
        its own id, and drops them once the status report lists the id as done. Made once each, in order, in local mode
        too, only the fields that were changed, so a change made here at the same time isn't undone."""
        cfg, eng = self.cfg, self.engine
        ips = setup.get("boxes")
        eng.extra_ips = [ip for ip in ips if isinstance(ip, str) and core.usable_ip(ip)][:core.MAX_BOXES] if isinstance(ips, list) else []
        made = False
        for e in setup.get("edits") if isinstance(setup.get("edits"), list) else []:
            eid = str(e.get("id") or "")[:60] if isinstance(e, dict) else ""
            if not eid or eid in cfg["setup_done"]:
                continue
            try:
                self._make_edit(e)
            except (TypeError, ValueError, KeyError, AttributeError, OverflowError) as err:
                print(f"change {eid} from XI Booking skipped: {err}")  # never tried again: it can't get better
            cfg["setup_done"] = (cfg["setup_done"] + [eid])[-core.SETUP_DONE_KEPT:]
            made = True
        if made:
            eng.test_zone = None  # the test follows a line in the list, and the lines may have moved
            self._status_dirty = True
            self._next_status = 0  # someone is watching the phone for it
            if self.on_setup:
                self.on_setup()

    def _make_edit(self, e):
        cfg, eng = self.cfg, self.engine
        zones, kind = cfg["zones"], e.get("kind")
        fields = e.get("fields") if isinstance(e.get("fields"), dict) else {}
        at = next((i for i, z in enumerate(zones) if z["id"] == e.get("zone")), None)
        if at is not None and zones[at]["source"] == "booking" and kind in ("zone", "remove"):
            return  # lights from XI Booking's Lights page are changed there
        if kind == "zone":
            fields = {k: v for k, v in fields.items() if k in core.ZONE_SETUP_FIELDS}
            if at is not None:
                zones[at] = core.normalize_zone({**zones[at], **fields})
            elif e.get("new") is True and core.usable_zone_id(e.get("zone")):
                z = core.normalize_zone({**core.DEFAULT_ZONE, **fields, "id": e["zone"]})
                after = next((i for i, x in enumerate(zones) if x["id"] == e.get("after")), len(zones) - 1)
                zones.insert(after + 1, z)
        elif kind == "remove" and at is not None:
            eng.forget_zone(zones.pop(at)["id"])
        elif kind == "order":
            want = {zid: i for i, zid in enumerate(e.get("zones") or [])}
            zones.sort(key=lambda z: want.get(z["id"], len(want)))  # ones it didn't know about stay at the end
        elif kind == "settings":
            fields = {k: v for k, v in fields.items() if k in core.SETTINGS_FIELDS or k == "play"}
            play = fields.pop("play", None)
            new = core.normalize_config({**cfg, **fields, "zones": []})
            cfg.update({k: new[k] for k in fields})
            if play is not None:
                i = next((i for i, p in enumerate(eng.playlist) if core.play_name(p) == play), None)
                if i is not None:
                    eng.load(i)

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
        t = self.cue_now()
        hold = self.hold_until()
        for at, c in self.cues():
            if at > t and (hold is None or at >= hold):
                return at, c
        return None

    def fire_due_cues(self, t):
        """Cues whose time has come since the last check fire here. `t` is cue_now()."""
        since, self._cue_check = self._cue_check, t
        m, before = self.mono(), self._cue_mono
        self._cue_mono = m
        if t - since > m - before + CLOCK_OFF:
            since = t - (m - before)  # the clock was put right: what it jumped over didn't come due just now
        if self.state != "paired" or self.mode != "remote":
            return False
        hold = self.hold_until()
        fired = False
        for at, c in self.cues():
            if since < at <= t and c["id"] not in self.fired and (hold is None or at >= hold):
                self.fired.add(c["id"])
                self._stop_autopilot()
                if self.engine.apply_scene(c.get("sceneId", "")):
                    self.engine.blackout = False
                    fired = True
                    self._quick_before, self._quick_name = {}, None
                    self._keep_scene(c.get("sceneId", ""))
                    self._report("cue", {"cueFired": c["id"]},
                                 self._change({"kind": "scene", "sceneId": c.get("sceneId", ""), "snap": False}))
        if fired:
            self._status_dirty = True
            if self.on_change:
                self.on_change()
        return fired

    def _keep_scene(self, scene_id):
        """A scene played here: the saved state says so too, for a restart or Back to remote before XI Booking has
        recorded it."""
        if self.payload:
            sc = self.engine.scene(scene_id)
            self.payload.update(sceneId=scene_id, overrides={}, blackout=False, sceneFade=None,
                                **({"beat": dict(sc["beat"])} if sc and sc.get("beat") else {}))

    def _stop_autopilot(self):
        """A cue or a scene picked by hand wins; XI Booking turns it off too when it records that."""
        self.engine.set_autopilot(None)
        if self.payload:
            self.payload["autopilot"] = None

    def _change(self, what):
        self._local_seq += 1
        return {"at": _iso_now(), "id": f"{int(self.now())}-{self._local_seq}", "what": what}

    # ------------------------------------------------------------ the local backup page (xi_local.py) ----
    QUICK_COLOURS = [("Red", "#ff0000"), ("Amber", "#ff9a00"), ("Warm white", "#ffd9a0"), ("Blue", "#0010ff"),
                     ("Purple", "#7a00ff"), ("Pink", "#ff1a8c"), ("Green", "#00ff20")]

    def _quick_colours(self):
        got = (self.payload or {}).get("quickColours")
        if isinstance(got, list) and got:
            return [(str(c.get("name")), core.normalize_look({"color": c.get("color")})["color"]) for c in got if isinstance(c, dict)]
        return list(self.QUICK_COLOURS)

    @staticmethod
    def _colourable(z):
        """Quick colours skip hazers and switches (a solid look would switch the haze off)."""
        jobs = {c.get("job") for c in z.get("channels") or [] if isinstance(c, dict)}
        return z["enabled"] and not (jobs & {"haze", "fan", "relay"})

    def _targets(self):
        out = []
        for z in self.cfg["zones"]:
            a = z["area"] or "Other"
            if self._colourable(z) and a not in out:
                out.append(a)
        return out + ["*"]

    def local_snapshot(self):
        """What the local page shows (read by the page's server thread; built from plain values)."""
        cfg, eng = self.cfg, self.engine
        pins = [p for p in (self.payload or {}).get("gridPins") or [] if isinstance(p, str)]
        scenes = list(cfg["scenes"])
        scenes.sort(key=lambda sc: pins.index(sc["id"]) if sc["id"] in pins else len(pins))
        targets = self._targets()
        want = str((self.payload or {}).get("quickTarget") or "")
        target = want if want in targets else next((t for t in targets if t.lower() == "stage"), "*")

        def swatch(sc):
            for look in sc["looks"].values():
                if look.get("mode") in ("solid", "pattern") and look.get("level", 1) > 0:
                    return look.get("color", "#d6d3d1")
            return "#d6d3d1"
        return {
            "scenes": [{"id": sc["id"], "name": sc["name"], "swatch": swatch(sc),
                        "strobe": any(core.is_strobe(core.normalize_look(lk)) for lk in sc["looks"].values())
                        or xi_beat.is_flashing(sc.get("beat"))} for sc in scenes],
            "current": cfg["current_scene"],
            "quick": getattr(self, "_quick_name", None),
            "colours": [{"name": n, "color": c} for n, c in self._quick_colours()],
            "targets": targets,
            "target": target,
            "master": int(round(cfg["master_level"] * 100)),
            "blackout": bool(eng.blackout),
            "handedOver": eng.handed_over,
        }

    def apply_local(self, what):
        """A tap on the local page (main thread): on the lights now, the same as a change from XI Booking, then
        reported to XI Booking, which records it when it can (last change wins there). Until it's recorded, syncs
        wait, so an older state from XI Booking never undoes the tap."""
        eng, cfg = self.engine, self.cfg
        kind = what.get("kind")
        changed = {}  # zone id -> its look now
        if kind == "scene":
            sc = eng.scene(what.get("sceneId") or "")
            if not sc:
                return False
            self._stop_autopilot()
            eng.apply_scene(sc["id"], 0.3 if what.get("snap") else None)
            eng.blackout = False
            self._quick_before, self._quick_name = {}, None
            self._keep_scene(sc["id"])
        elif kind == "colour":
            names = dict(self._quick_colours())
            if what.get("name") not in names:
                return False
            target = what.get("target") or "*"
            look = core.normalize_look({"mode": "solid", "color": names[what["name"]], "level": 1})
            before = getattr(self, "_quick_before", None) or {}
            for i, z in enumerate(cfg["zones"]):
                if self._colourable(z) and (target == "*" or (z["area"] or "Other") == target):
                    before.setdefault(z["id"], dict(z["look"]))
                    eng.set_look(i, look, 0.3)
                    changed[z["id"]] = z["look"]
                    if eng.autopilot:
                        eng.autopilot["keep"].add(z["id"])
            self._quick_before, self._quick_name = before, what["name"]
            eng.blackout = False
        elif kind == "back":
            before = getattr(self, "_quick_before", None) or {}
            sc = eng.scene(cfg["current_scene"])
            for i, z in enumerate(cfg["zones"]):
                if z["id"] in before:
                    eng.set_look(i, before[z["id"]], 0.3)
                    changed[z["id"]] = z["look"]
                elif sc and z["id"] in sc["looks"] and not before:
                    eng.set_look(i, sc["looks"][z["id"]], 0.3, eng.scene_start)
                    changed[z["id"]] = z["look"]
            self._quick_before, self._quick_name = {}, None
            eng.blackout = False
        elif kind == "master":
            cfg["master_level"] = core.clamp(float(what.get("level", 100)) / 100, 0, 1)
        elif kind == "blackout":
            eng.blackout = bool(what.get("on"))
        elif kind == "takeBack":  # from the console, also when the internet is down
            eng.handed_over = False
            if self.payload:
                self.payload["handedOver"] = False
        else:
            return False
        if self.payload:  # the saved state, for a restart before XI Booking has recorded this
            self.payload["overrides"] = {**(self.payload.get("overrides") or {}), **changed}
            self.payload["master"], self.payload["blackout"] = cfg["master_level"], bool(eng.blackout)
        if self.state == "paired":
            self._report("local", {"localChange": self._change(what)})
        self._status_dirty = True
        if self.on_change:
            self.on_change()
        return True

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
                "look": core.one_look(z["look"]),
                "source": z["source"],
                "setup": {k: z[k] for k in core.ZONE_SETUP_FIELDS},
            })
        out = {
            "mode": self.mode,
            "appVersion": self.app_version,
            "knows": KNOWS,
            "fps": round(getattr(self, "fps", 0) or 0),
            "sceneId": cfg["current_scene"],
            "blackout": bool(eng.blackout),
            "zones": zones,
            # each box once: health, its own name, the universes its outputs are set to, two senders (Dec 17)
            "boxes": [eng.nodes.box_report(ip) for ip in dict.fromkeys([z["ip"] for z in cfg["zones"] if z["enabled"] and z["ip"]] + eng.extra_ips)][:core.MAX_BOXES],
            "media": [os.path.basename(p) for p in core.scan_media(eng.media_dir())][:300],
            "beat": eng.beat_tracker.status(),
            "update": {"checkId": cfg.get("update_check_done", ""), "message": self.update_message[:200],
                       "at": self.update_at},
            "push": self.push.status(),
            "localUrl": self.local_url,
            "applied": {"version": self.applied_version},
            # Boxes & zones: the changes made so far, and this app's own settings
            "setupDone": cfg["setup_done"],
            "settings": {**{k: cfg[k] for k in core.SETTINGS_FIELDS}, "play": core.play_name(eng.current_entry()),
                         "media_folder": str(cfg["media_folder"])[:200], "booking_url": cfg["booking_url"][:200]},
            "addresses": self.addresses[:8],
        }
        if self.scan_result:
            out["scan"] = self.scan_result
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
        online = self.mono() - self.last_ok < 60
        mode = "LOCAL (XI Booking changes wait)" if self.mode == "local" else "remote"
        instant = "instant updates on" if self.push.connected else "instant updates off (checking every 10 s)"
        local = f" · local page {self.local_url}" if self.local_url else ""
        off = self.clock_error()
        clock = (f" · this PC's clock is {round(abs(off) / 60) or 1} min {'fast' if off > 0 else 'slow'}: "
                 "cues go by XI Booking's time") if abs(off) >= 45 else ""
        return f"XI Booking: {'online' if online else 'offline, keeping last look'} · {mode} · {instant}{local}{clock}"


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
    assert link.payload["sceneId"] == "s2", "a restart now comes back with the cue's scene"
    assert not link.fire_due_cues(1012.0)
    # until XI Booking has recorded the cue, its older state is not applied (or the lights would jump back)
    link._busy = False
    link._next_status = clock[0] + 99
    link.tick()
    assert sent[-1][0] == "cue" and sent[-1][1][2] == {"cueFired": "c1"}
    link._results.put(("sync", dict(payload, version="9.2", sceneId="s1"), None))
    link.tick()
    assert cfg["current_scene"] == "s2" and not link._start_sync()
    link._busy = False
    link._results.put(("cue", None, OSError("offline")))
    link.tick()
    assert len(link._reports) == 1, "no internet: kept"
    clock[0] = 1030.0
    link._next_status = clock[0] + 99
    link._busy = False
    link.tick()
    assert sent[-1][0] == "local" and sent[-1][1][2]["localChange"]["what"] == {"kind": "scene", "sceneId": "s2", "snap": False}
    link._handle("local", {"ok": True}, None)
    assert not link._reports and link._next_sync == 0
    # the PC's clock is 73 minutes slow: cues go by XI Booking's time, and what the first answer jumps over doesn't fire
    link.payload["cues"].append({"id": "slow", "at": "1970-01-01T01:40:00Z", "sceneId": "s1", "label": "Late show"})  # 6000 s
    link.payload["cues"].append({"id": "missed", "at": "1970-01-01T01:00:00Z", "sceneId": "s1", "label": "Before"})   # 3600 s
    link._hear_clock({"Date": "Thu, 01 Jan 1970 01:30:10 GMT"}, clock[0])                                             # 5410 s
    assert abs(link.clock_error() + 4380.5) < 1 and "73 min slow" in link.summary(), link.summary()
    assert not link.fire_due_cues(link.cue_now()), "a cue the clock jumped over doesn't fire"
    clock[0] += 600
    assert link.fire_due_cues(link.cue_now()) and cfg["current_scene"] == "s1"
    link._reports.clear()
    link._server_clock = None
    link._cue_check, clock[0] = 1012.0, 1012.0
    link._cue_mono = 1012.0
    cfg["current_scene"] = "s2"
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

    # Find boxes: one search per request, in any mode, and the answer goes out with the next status report
    assert "scan" not in link.status()
    asked, answer = [], {"id": "f1", "error": "", "onNetwork": True, "boxes": [{"ip": "2.0.0.108"}]}
    real = eng.nodes
    eng.nodes = type("Nodes", (), {"start_scan": lambda _, i, ips: asked.append(i), "status": lambda _, ip: "unknown",
                                   "box_report": lambda _, ip: {}, "scan_tick": lambda _: answer if asked else None})()
    link._handle("sync", {"changed": True, "version": "u3", "findBoxes": {"id": "f1"}}, None)
    link._status_dirty = False
    link._run_scan()
    link._run_scan()
    assert asked == ["f1"] and link._status_dirty and link._next_status == 0, asked
    assert link.status()["scan"]["boxes"] == [{"ip": "2.0.0.108"}] and link.status()["scan"]["at"]
    eng.nodes = real

    # ---- Dec 18: instant updates, "applied", Snap, and the local backup page ----
    link3 = Link(cfg, eng, now=lambda: clock[0])
    sent3 = []
    link3._send = lambda kind, *args: sent3.append((kind, args))
    link3.mode = "remote"
    cfg["booking_token"] = "t" * 40
    link3.state = "paired"
    fast = link3._fast_jobs = queue.Queue()  # no worker reads this one: nothing goes out on the network
    link3.version = "20.1"
    # a push for a version we already have does nothing; a newer one syncs at once on the fast thread's queue
    link3._push_wake(20)
    assert fast.empty()
    link3._push_wake(21)
    kind, args = fast.get_nowait()
    assert kind == "sync" and args[1] == f"{DEVICE_PATH}?v=20.1" and link3._sync_busy
    link3._push_wake(22)  # while that one is out: one more straight after, not a pile
    assert fast.empty() and link3._sync_again
    # the sync comes back: applied with Snap's fade, and "applied" goes at once
    s3 = dict(payload, version="22.5", sceneId="s2", sceneFade=0.3, claim=cfg["link_claim"],
              push={"provider": "pusher", "key": "bad key!", "cluster": "us3", "channel": "private-xi-lighting-xi"})
    cfg["current_scene"] = "s1"
    link3._results.put(("sync", s3, None))
    link3.tick()
    assert cfg["current_scene"] == "s2" and eng.fades and link3.applied_version == 22
    fz = eng.fades.get("bar") or {}
    assert not fz or abs(fz.get("dur", 0.3) - 0.3) < 1e-6, fz
    ap = [a for k, a in sent3 if k == "applied"]
    assert ap and ap[-1][2]["applied"]["version"] == 22 and ap[-1][2]["applied"]["at"], sent3
    assert link3.push.info is None, "a malformed push field means off"
    assert link3.status()["push"] == {"connected": False, "since": ""} and link3.status()["applied"] == {"version": 22}
    # a fetch older than the pushed version is tried again shortly
    link3._push_v = 30
    link3._push_until = clock[0] + 3
    link3._handle("sync", {"changed": False, "pollSeconds": 10}, None)
    assert link3._next_sync <= clock[0] + 0.31

    # local page: a scene tap goes on the lights now, waits to be recorded, and holds off syncs until it is
    snap = link3.local_snapshot()
    assert [x["id"] for x in snap["scenes"]] == ["s1", "s2"] and snap["target"] == "*" and snap["colours"][0]["name"] == "Red"
    assert "Bar" in snap["targets"]
    link3.state = "paired"
    assert link3.apply_local({"kind": "scene", "sceneId": "s1", "snap": True}) and cfg["current_scene"] == "s1"
    assert link3._reports and not link3._start_sync()
    sent3.clear()
    link3._busy = False
    link3._next_status = clock[0] + 99
    link3.tick()
    assert sent3 and sent3[-1][0] == "local" and sent3[-1][1][2]["localChange"]["what"] == {"kind": "scene", "sceneId": "s1", "snap": True}
    link3._handle("local", {"ok": True}, None)
    assert not link3._reports and link3._next_sync == 0
    # quick colour on one area, then Back to scene puts back what it had
    bar_i = [z["id"] for z in cfg["zones"]].index("bar")
    eng.set_look(bar_i, {"mode": "solid", "color": "#123456"})
    link3.apply_local({"kind": "colour", "name": "Blue", "target": "Bar"})
    assert cfg["zones"][bar_i]["look"]["color"] == "#0010ff" and cfg["zones"][0]["look"]["mode"] != "solid"
    assert link3.local_snapshot()["quick"] == "Blue"
    link3.apply_local({"kind": "back"})
    assert cfg["zones"][bar_i]["look"]["color"] == "#123456"
    link3.apply_local({"kind": "master", "level": 40})
    assert cfg["master_level"] == 0.4
    link3.apply_local({"kind": "blackout", "on": True})
    assert eng.blackout
    assert not link3.apply_local({"kind": "scene", "sceneId": "nope"})
    eng.blackout = False
    # several taps while the internet is down are all recorded, in order; one XI Booking can't take is given up
    assert [r["body"]["localChange"]["what"]["kind"] for r in link3._reports] == ["colour", "back", "master", "blackout"]
    link3._handle("local", None, OSError("offline"))
    assert len(link3._reports) == 4
    link3._handle("local", None, urllib.error.HTTPError("", 400, "Bad request", None, None))
    assert len(link3._reports) == 3
    assert link3.payload["master"] == 0.4 and link3.payload["blackout"] is True
    # a new code that runs out leaves the PC connected as it was; a late answer after Cancel is ignored
    link3.start_pairing()
    link3._handle("pair_start", {"key": "k" * 32, "code": "654321"}, None)
    link3._handle("pair_wait", {"state": "expired"}, None)
    assert link3.state == "paired" and "ran out" in link3.message
    link3._handle("pair_start", {"key": "k" * 32, "code": "111111"}, None)
    assert link3.pair_code == ""
    # after Disconnect, an answer that was on its way changes nothing
    link3.unpair()
    assert not link3._handle("sync", dict(payload, version="40.1"), None) and cfg["link_cache"] == {}
    assert core.is_strobe(core.normalize_look({"mode": "pattern", "pattern": "Theater Chase", "speed": 2}))
    assert not core.is_strobe(core.normalize_look({"mode": "pattern", "pattern": "Theater Chase"}))
    setup_selftest()
    print("link selftest ok")


def show_selftest():
    """Dec 28's parts of XI Booking's payload: timelines, venue-wide patterns, Flash, Autopilot, the live channel view and
    handing over to a console."""
    import tempfile
    d = tempfile.mkdtemp()
    cfg = core.normalize_config({"media_folder": d, "booking_token": "t" * 40, "scenes_sent": True, "zones": [
        dict(core.DEFAULT_ZONE, name="Bar", area="Bar", ip="127.0.0.1", cols=4, layout="RGB", id="bar"),
        dict(core.DEFAULT_ZONE, name="Hall", area="Hall", ip="127.0.0.1", cols=4, layout="RGB", universe=1, id="hall")]})
    eng = core.Engine(cfg, d)
    eng.nodes.close()
    clock = [1000.0]
    eng.mono = lambda: clock[0]
    link = Link(cfg, eng, now=lambda: clock[0])
    sent = []
    link._send = lambda kind, *args: sent.append((kind, args))

    def solid(c):
        return {"mode": "solid", "color": c}
    red, green, blue = solid("#ff0000"), solid("#00ff00"), solid("#0000ff")
    line = dict(red, steps=[{"look": red, "loops": 1}, {"look": green, "loops": 1}], cycle=2)
    scenes = [{"id": "a", "name": "A", "fadeSeconds": 0, "looks": {"bar": line, "hall": line}, "beat": None},
              {"id": "b", "name": "B", "fadeSeconds": 0, "looks": {"bar": blue, "hall": blue}, "beat": {"on": True, "low": 40, "high": 100}}]
    base = {"version": "1.0", "sceneId": "a", "scenes": scenes, "overrides": {}, "master": 1.0, "areaLevels": {}, "blackout": False,
            "cues": [], "claim": 0, "beat": {"on": False}, "autopilot": None, "flash": None, "watch": None, "handedOver": False,
            "venue": {"rows": 2, "cols": 8, "bars": 8, "len": 1, "gap": [1, 1], "zones": {
                "bar": {"xy": [[i / 7, 0] for i in range(4)], "at": [[i, 0] for i in range(4)]},
                "hall": {"xy": [[(4 + i) / 7, 1] for i in range(4)], "at": [[4 + i, 0] for i in range(4)]}}}}

    def get(n, **more):
        link._handle("sync", dict(base, version=f"{n}.0", changed=True, pollSeconds=5, **more), None)

    def colours():
        eng.tick(0.0)
        return ["".join("BGR"[k] for k in range(3) if g[0, 0, k]) for g in eng.zone_grids]
    get(1)
    assert set(eng.venue) == {"bar", "hall"} and colours() == ["R", "R"]
    eng.tick(4.5)
    assert colours() == ["G", "G"], "the timeline moves on by itself"
    get(2)
    assert colours() == ["G", "G"], "the same scene sent again doesn't start over"
    get(3, overrides={"bar": blue})
    eng.tick(0.5)
    assert colours() == ["B", "G"]
    get(4)
    eng.tick(0.5)
    assert colours() == ["G", "G"], "an area back from a change joins the scene where it is"
    assert "steps" not in link.status()["zones"][0]["look"] and "timeline" in link.status()["knows"]

    # Flash: only while held, never from a saved state
    get(5, flash={"zones": {"hall": [1]}, "secondsLeft": 8})
    eng.tick(0.0)
    assert list(eng.zone_grids[1][0, 1]) == [255] * 3 and list(eng.zone_grids[1][0, 0]) == [0, 255, 0]
    clock[0] += 9
    eng.tick(0.0)
    assert list(eng.zone_grids[1][0, 1]) == [0, 255, 0], "it lets go by itself"

    # Autopilot: at the tapped tempo, leaves areas set by hand alone, stops for a scene picked here
    pilot = {"bpm": 120, "loops": 1, "scenes": ["a", "b", "gone"]}
    get(6, autopilot=pilot, overrides={"hall": red})
    assert link.engine.autopilot_scene() == "a"
    eng.tick(4.1)
    link.tick()
    assert cfg["current_scene"] == "b" and colours()[0] == "B" and colours()[1] == "R" and eng.beat["on"], eng.beat
    get(7, autopilot=pilot, overrides={"hall": red})
    assert cfg["current_scene"] == "b" and eng.beat["on"], "a change somewhere doesn't send it back to the first"
    eng.tick(4.0)
    assert cfg["current_scene"] == "a" and not eng.beat["on"], "a scene without Beat sync has it as XI Booking set it"
    link._status_dirty = False
    link.tick()
    assert link._status_dirty, "XI Booking hears which scene is on"
    assert link.apply_local({"kind": "scene", "sceneId": "b", "snap": True}) and eng.autopilot is None
    link._reports.clear()

    # the live channel view: what really goes out, while someone looks
    sent.clear()
    get(8, watch={"ip": "127.0.0.1", "port": 1, "secondsLeft": 30}, overrides={"hall": green})
    for _ in range(6):
        clock[0] += 0.11
        eng.tick(0.1)
    link.tick()
    got = [a[2]["channels"] for k, a in sent if k == "channels"]
    assert len(got) == 1 and got[0]["port"] == 1 and len(got[0]["frames"]) == 6, got
    assert base64.b64decode(got[0]["frames"][-1])[:6] == bytes([0, 255, 0, 0, 255, 0])
    clock[0] += 1
    eng.tick(0.1)
    link.tick()
    assert sum(k == "channels" for k, _ in sent) == 1, "one at a time"
    clock[0] += 60
    eng.tick(0.1)
    assert not eng.watch_frames

    # handed over: not one packet, not even a dark one, until it's taken back
    out = []
    eng.net.send = lambda ip, port, data: out.append((port, bytes(data)))
    eng.tick(0.1)
    assert {p for p, _ in out} == {0, 1}
    out.clear()
    get(9, handedOver=True, blackout=True)
    link.mode = "local"
    get(10, handedOver=True, blackout=True)
    eng.tick(0.1)
    eng.all_dark()
    assert not out and eng.packets_last_frame == 0 and link.local_snapshot()["handedOver"]
    again = Link(cfg, eng, now=lambda: clock[0])
    assert eng.handed_over, "still so after a restart"
    assert again.apply_local({"kind": "takeBack"}) and again._reports[-1]["body"]["localChange"]["what"] == {"kind": "takeBack"}
    eng.tick(0.1)
    assert out and not cfg["link_cache"]["handedOver"]
    print("show selftest ok")


def setup_selftest():
    """Boxes & zones on a phone: each change made once, only what was sent, in local mode too, and reported back."""
    import tempfile
    d = tempfile.mkdtemp()
    cfg = core.normalize_config({"media_folder": d, "zones": [
        dict(core.DEFAULT_ZONE, name="Main Array", ip="127.0.0.1", subnet=3, cols=35, rows=12, layout="L", row_per_universe=True, id="arr"),
        dict(core.DEFAULT_ZONE, name="Bar pars", area="Bar", ip="127.0.0.1", cols=6, layout="DRGB", id="bar"),
        dict(core.DEFAULT_ZONE, name="From Lights", ip="127.0.0.1", id="g1", source="booking", channels=[{"job": "red"}]),
    ]})
    eng = core.Engine(cfg, d)
    eng.nodes.close()
    link = Link(cfg, eng)
    calls = []
    link.on_setup = lambda: calls.append(1)
    link.mode = "local"
    main = json.dumps(cfg["zones"][0])
    ids = lambda: [z["id"] for z in cfg["zones"]]

    def send(*edits, **more):
        link.apply_zone_setup({"edits": list(edits), **more})
    # adding: right after the zone it was copied from, unsafe fields dropped, out-of-range numbers brought in
    add = {"id": "e1", "kind": "zone", "zone": "stage", "new": True, "after": "arr", "fields": {
        "name": "Stage", "area": "Stage", "ip": "2.0.0.50", "net": 1, "subnet": 2, "universe": 99, "layout": "drgbw", "cols": 4,
        "region": [0.5, 0, 0.9, 1], "source": "booking", "look": {"mode": "off"}, "id": "arr"}}
    send(add, boxes=["2.0.0.60", "2.200", 7])
    st = cfg["zones"][1]
    assert ids() == ["arr", "stage", "bar", "g1"] and st["universe"] == 15 and st["layout"] == "DRGBW" and st["source"] == ""
    assert st["region"] == [0.5, 0, 0.5, 1] and st["look"]["mode"] == "follow" and eng.poll_ips() == ["127.0.0.1", "2.0.0.50", "2.0.0.60"]
    assert json.dumps(cfg["zones"][0]) == main and link.mode == "local", "nothing else moved"
    # the same change again (every sync carries it until it's reported) does nothing, also after someone edits here
    st["name"] = "Changed on the PC"
    send(add)
    assert len(cfg["zones"]) == 4 and cfg["zones"][1]["name"] == "Changed on the PC" and len(calls) == 1
    # only the fields sent change; a zone's look stays; a zone deleted here meanwhile isn't made again
    eng.set_look(1, {"mode": "solid", "color": "#ff0000"})
    send({"id": "e2", "kind": "zone", "zone": "stage", "fields": {"universe": 3, "enabled": False}},
         {"id": "e3", "kind": "zone", "zone": "gone", "fields": {"universe": 3}},
         {"id": "e4", "kind": "zone", "zone": "g1", "fields": {"ip": "9.9.9.9"}}, {"id": "e5", "kind": "remove", "zone": "g1"},
         {"id": "e6", "kind": "zone", "zone": "bar", "fields": {"cols": "many"}}, "junk", {"kind": "remove", "zone": "arr"})
    st = cfg["zones"][1]
    assert (st["name"], st["universe"], st["enabled"], st["look"]["color"]) == ("Changed on the PC", 3, False, "#ff0000")
    assert ids() == ["arr", "stage", "bar", "g1"] and cfg["zones"][3]["ip"] == "127.0.0.1" and cfg["zones"][2]["cols"] == 6
    send({"id": "e7", "kind": "order", "zones": ["bar", "arr"]}, {"id": "e8", "kind": "remove", "zone": "stage"},
         {"id": "e9", "kind": "order", "zones": [["x"]]})
    assert ids() == ["bar", "arr", "g1"] and json.dumps(cfg["zones"][1]) == main
    # settings: only the listed ones, kept in range
    cfg["booking_token"] = "t" * 40
    send({"id": "s1", "kind": "settings", "fields": {"gamma": 9, "fps": 31, "pan_dir": "up", "bind_ip": "2.0.0.10", "booking_token": "x",
                                                     "media_folder": "/", "play": "pattern:Plasma"}})
    assert (cfg["gamma"], cfg["fps"], cfg["pan_dir"], cfg["bind_ip"]) == (4.0, 30, "up", "2.0.0.10")
    assert cfg["booking_token"] == "t" * 40 and cfg["media_folder"] == d and eng.current_entry() == "pattern:Plasma"
    # the report: what was done, and every field to show on the phone
    rep = json.loads(json.dumps(link.status()))
    assert rep["setupDone"] == ["e1", "e2", "e3", "e4", "e5", "e6", "e7", "e8", "e9", "s1"] and rep["settings"]["play"] == "pattern:Plasma"
    assert set(rep["zones"][1]["setup"]) == set(core.ZONE_SETUP_FIELDS) and rep["zones"][1]["setup"]["row_per_universe"] is True
    assert "2.0.0.60" not in [b["ip"] for b in rep["boxes"]] and "booking_token" not in rep["settings"]
    # what was done is kept with the zones, so a restart doesn't make a change twice
    assert core.normalize_config(json.loads(json.dumps(cfg)))["setup_done"] == rep["setupDone"]
    # Test from the phone lights a zone made here with the rows-then-columns check
    eng.net.send = lambda *a: None
    eng.clock = lambda: 100.0
    link.apply_setup({"test": {"zone": "bar", "id": "t1", "secondsLeft": 20}})
    eng.tick(0.02)
    assert eng.zone_grids[0][0].max(axis=1).tolist() == [255, 90, 90, 90, 90, 90]
    eng.net.sock.close()
