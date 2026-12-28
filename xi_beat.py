"""Beat sync: hears the DJ booth's beat over Pioneer Pro DJ Link and works out the pulse (Sophi, Dec 6).

The CDJs send a beat packet on UDP port 50001 at the start of every beat they play: the track's BPM, the pitch
fader and the beat's place in the bar (layout from Deep Symmetry's Beat Link: magic header "Qspt1WmJOL", packet
type 0x28 at 0x0a, device number at 0x21, pitch at 0x55 (3 bytes, 0x100000 = normal speed), BPM x 100 at 0x5a,
beat within bar at 0x5c; 96 bytes). This only listens, so it never joins the DJ network as a player.

Following a deck: the first player whose beats arrive is followed until it has been silent 2 seconds, then the
next one that plays. The mixer's own beat packets (device 33 and up) are ignored, so stopping the music stops
the pulse. XI Booking's src/lib/lighting-beat.ts pulseLevel() is the same curve as beat_level() here.
"""

import socket
import threading
import time

BEAT_PORT = 50001
MAGIC = b"Qspt1WmJOL"
BEAT_TYPE = 0x28
NEUTRAL_PITCH = 0x100000
NO_BEAT_SECONDS = 4.0      # no beat this long: lights hold at Highest
SWITCH_DECK_SECONDS = 2.0  # the followed deck silent this long: follow whichever plays next
MOTION_REF_BPM = 120.0     # patterns locked to the beat move at their normal speed at this tempo
FLASHING_DEPTH = 70        # a pulse on every beat deeper than this counts as flashing
BIND_RETRY_SECONDS = 10    # the port is taken: how often to try again
PULSE_FADE = 0.7           # the fade from Highest to Lowest takes this much of the beat (or bar)
DEFAULT_BEAT = {"on": False, "low": 30, "high": 100, "bar": False, "areas": []}


def normalize_beat(b):
    """Same rules as XI Booking's normalizeBeat."""
    b = b if isinstance(b, dict) else {}
    try:
        low = max(0, min(100, int(round(float(b.get("low", 30))))))
        high = max(0, min(100, int(round(float(b.get("high", 100))))))
    except (TypeError, ValueError):
        low, high = 30, 100
    if low > high:
        low, high = high, low
    areas = []
    for a in b.get("areas") or []:
        a = str(a).strip()[:40]
        if a and a not in areas:
            areas.append(a)
    return {"on": b.get("on") is True, "low": low, "high": high, "bar": b.get("bar") is True, "areas": areas[:30]}


def is_flashing(b):
    """A deep pulse on every beat (same rule as XI Booking's isFlashingBeat)."""
    return bool(b) and b["on"] and not b["bar"] and b["high"] - b["low"] > FLASHING_DEPTH


def parse_beat_packet(data):
    """(device, effective bpm, beat within bar 1-4) for a CDJ beat packet, else None."""
    if len(data) < 96 or data[:10] != MAGIC or data[0x0a] != BEAT_TYPE:
        return None
    device = data[0x21]
    pitch = int.from_bytes(data[0x55:0x58], "big")
    bpm = int.from_bytes(data[0x5a:0x5c], "big") / 100.0
    beat = data[0x5c]
    if bpm <= 0 or pitch <= 0:
        return None
    eff = bpm * pitch / NEUTRAL_PITCH
    if not 20 <= eff <= 400:
        return None
    return device, eff, beat if 1 <= beat <= 4 else 1


def beat_level(settings, phase):
    """Brightness factor 0-1: Highest on the beat, an eased fade to Lowest, then Lowest. phase None = no beat."""
    lo, hi = settings["low"] / 100.0, settings["high"] / 100.0
    if phase is None:
        return hi
    p = min(1.0, max(0.0, phase) / PULSE_FADE)
    eased = 1 - (1 - p) * (1 - p)
    return hi - (hi - lo) * eased


class BeatTracker:
    """Keeps the followed deck's last beat. feed() is called with each packet; thread-safe enough (plain floats)."""

    def __init__(self, clock=time.monotonic):
        self.clock = clock
        self.deck = 0
        self.bpm = 0.0
        self.beat_in_bar = 1
        self.last_beat = None
        self.nudge = 0.0  # seconds; positive = lights later
        self.count = 0    # beats heard so far (from any deck), for locking pattern motion to the beat

    def feed(self, data, at=None):
        got = parse_beat_packet(data)
        if not got:
            return False
        device, bpm, beat = got
        if device == 0 or device > 16:  # mixers and computers: not a player
            return False
        t = self.clock() if at is None else at
        if self.deck and device != self.deck and self.last_beat is not None and t - self.last_beat < SWITCH_DECK_SECONDS:
            return False
        self.deck, self.bpm, self.beat_in_bar, self.last_beat = device, bpm, beat, t
        self.count += 1
        return True

    def heard(self, now=None):
        now = self.clock() if now is None else now
        return self.last_beat is not None and now - self.last_beat < NO_BEAT_SECONDS

    def phase(self, bar=False, now=None):
        """0 on the beat (or the bar's first beat) to 1 at the next; None when no beat has come for a while."""
        place = self._place(now)
        if place is None:
            return None
        k, frac = place
        if bar:
            pos = self.beat_in_bar - 1 + k + frac
            if k:
                pos %= 4
            return min(1.0, pos / 4.0)
        return frac

    def _place(self, now=None):
        """(beats from the last one heard, how far through that beat 0-1), with the nudge applied; None when no beat
        has come for a while. Nudged later, the lights are still finishing the beat before (-1) when a new one is
        heard; nudged earlier, they start the next one (+1) just before it arrives."""
        now = self.clock() if now is None else now
        if not self.heard(now) or self.bpm <= 0:
            return None
        interval = 60.0 / self.bpm
        since = (now - self.nudge - self.last_beat) / interval
        if since < 0:
            return (-1, max(0.0, 1.0 + since)) if self.count > 1 else (0, 0.0)
        lead = max(0.0, -self.nudge) / interval
        if lead and 1.0 <= since <= 1.0 + lead:
            return 1, min(1.0, since - 1.0)
        return 0, min(1.0, since)

    def beats(self, now=None):
        """A beat clock for pattern motion: whole beats heard plus an eased push through the
        current one (fast right after the beat, settling before the next), so motion surges
        on every beat. None when no beat has come for a while."""
        place = self._place(now)
        if place is None:
            return None
        k, ph = place
        return (self.count - 1 + k) + (1 - (1 - ph) ** 3)

    def status(self, now=None):
        heard = self.heard(now)
        return {"heard": heard, "bpm": round(self.bpm, 1) if heard else 0, "deck": self.deck if heard else 0}


class BeatListener:
    """Listens on UDP 50001 in a background thread. If the port can't be opened (rekordbox running on this PC,
    another copy of the app) it says so in `problem`, the lights simply don't pulse, and it tries again every
    few seconds, so closing the other program is enough (Dec 28: it used to try once, at start-up)."""

    def __init__(self, tracker, port=BEAT_PORT, retry=BIND_RETRY_SECONDS):
        self.tracker = tracker
        self.port = port
        self.retry = retry
        self.problem = ""
        self.sock = None
        self._stop = threading.Event()
        self._open()
        threading.Thread(target=self._run, daemon=True).start()

    def _open(self):
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        try:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            s.bind(("", self.port))
            s.settimeout(1.0)
        except OSError as e:
            s.close()
            self.problem = (f"Can't listen for the DJ booth: another program (usually rekordbox) or Windows itself is "
                            f"holding port {self.port}. Trying again every {self.retry:g} seconds. ({e})")
            return
        self.problem = ""
        self.sock = s

    def _run(self):
        while not self._stop.is_set():
            if self.sock is None:
                if not self._stop.wait(self.retry):
                    self._open()
                continue
            try:
                data, _ = self.sock.recvfrom(2048)
            except socket.timeout:
                continue
            except ConnectionResetError:
                continue  # Windows reports an unreachable reply this way: the port itself is fine
            except OSError:
                if self._stop.is_set():
                    break
                self.sock.close()
                self.sock = None
                continue
            self.tracker.feed(data)

    def close(self):
        self._stop.set()
        if self.sock:
            try:
                self.sock.close()
            except OSError:
                pass


def beat_packet(device=2, bpm=128.0, pitch=NEUTRAL_PITCH, beat=1):
    """A beat packet as a CDJ sends it (for the self-test)."""
    data = bytearray(96)
    data[:10] = MAGIC
    data[0x0a] = BEAT_TYPE
    data[0x21] = device
    data[0x55:0x58] = int(pitch).to_bytes(3, "big")
    data[0x5a:0x5c] = int(round(bpm * 100)).to_bytes(2, "big")
    data[0x5c] = beat
    return bytes(data)


def beat_selftest():
    assert parse_beat_packet(beat_packet()) == (2, 128.0, 1)
    assert parse_beat_packet(b"nope") is None
    faster = parse_beat_packet(beat_packet(bpm=120, pitch=NEUTRAL_PITCH * 1.05))
    assert abs(faster[1] - 126.0) < 0.01
    t = [100.0]
    tr = BeatTracker(clock=lambda: t[0])
    assert tr.phase() is None and not tr.heard()
    assert tr.feed(beat_packet(device=2, bpm=120, beat=1))
    assert not tr.feed(beat_packet(device=33, bpm=120))        # the mixer is ignored
    assert not tr.feed(beat_packet(device=3, bpm=124))         # another deck while deck 2 plays
    t[0] += 0.25                                               # half a beat at 120 BPM
    assert abs(tr.phase() - 0.5) < 1e-6
    assert abs(tr.phase(bar=True) - 0.125) < 1e-6
    t[0] += 3.0                                                # deck 2 went quiet
    assert tr.feed(beat_packet(device=3, bpm=124, beat=3)) and tr.deck == 3
    t[0] += 5.0
    assert tr.phase() is None and tr.status() == {"heard": False, "bpm": 0, "deck": 0}
    # Nudge moves the flash itself, not only the fade after it (120 BPM: a beat every 0.5 s)
    for nudge in (0.1, -0.1):
        t[0] = 200.0
        tr = BeatTracker(clock=lambda: t[0])
        tr.nudge = nudge
        flashes, clock_was = [], None
        for ms in range(0, 3000, 10):
            t[0] = 200.0 + ms / 1000.0
            if ms % 500 == 0:
                tr.feed(beat_packet(device=1, bpm=120))
            if ms > 600 and tr.phase() < 0.01:
                flashes.append(ms % 500)
            now_at = tr.beats()
            assert ms <= 600 or now_at >= clock_was - 1e-6, "the beat clock never runs backwards"
            clock_was = now_at
        assert flashes and all(f == (100 if nudge > 0 else 400) for f in flashes), (nudge, flashes)
    s = normalize_beat({"on": True, "low": 90, "high": 20})
    assert (s["low"], s["high"]) == (20, 90)
    assert abs(beat_level({"low": 30, "high": 100}, 0) - 1.0) < 1e-9
    assert abs(beat_level({"low": 30, "high": 100}, 0.7) - 0.3) < 1e-9
    assert abs(beat_level({"low": 30, "high": 100}, None) - 1.0) < 1e-9
    # A taken port is tried again, and heard once it's free
    held = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    if hasattr(socket, "SO_EXCLUSIVEADDRUSE"):  # how another program holds a port on Windows
        held.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
    held.bind(("", 0))
    port = held.getsockname()[1]
    tr = BeatTracker()
    lis = BeatListener(tr, port=port, retry=0.05)
    assert lis.problem and lis.sock is None, "a held port is reported"
    held.close()
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as out:
        for _ in range(100):
            if tr.heard():
                break
            if not lis.problem:
                out.sendto(beat_packet(), ("127.0.0.1", port))
            time.sleep(0.05)
    assert tr.heard() and not lis.problem, "the port is picked up once it is free"
    lis.close()
    return True
