"""
XI Pattern Master — engine.

Everything renders onto one master canvas (a video frame or a panning image).
Each ZONE is a DMX output: it samples a rectangle of that canvas at its own
pixel resolution and writes the result into Art-Net universes using its own
IP / Net / Sub-Net / Universe / start channel and fixture channel layout.
Zones may share a universe (e.g. pars at channel 100+ on the array's universe);
buffers are merged and each universe is sent once per frame.

No GUI code here; xi_pattern_master.py is the app. `python xi_core.py --headless`
runs the engine without a window.
"""
import copy
import json
import os
import socket
import struct
import sys
import time

import cv2
import numpy as np

import xi_patterns

PATTERN_PREFIX = "pattern:"

VIDEO_EXT = {".mp4", ".mov", ".avi", ".mkv", ".webm", ".m4v", ".gif", ".wmv", ".mpg"}
IMAGE_EXT = {".png", ".jpg", ".jpeg", ".bmp", ".tif", ".tiff", ".webp"}
PAN_DIRS = ["left", "right", "up", "down"]
MAX_FPS = 120
FPS_OPTIONS = [12, 24, 30, 60, 120]
CONFIG_VERSION = 2
FIT_MODES = ["crop", "stretch"]

# Fixture layout letters, one per DMX channel of a single pixel/fixture:
#   L = luminance (single-colour bulbs / dimmer)   R G B W = colour channels
#   D = fixed full (255), e.g. a master dimmer     0 = fixed zero, e.g. strobe off
#   A = amber (approximated from R/G)
LAYOUT_CHARS = set("LRGBWDA0")

DEFAULT_ZONE = {
    "name": "New zone",
    "enabled": True,
    "ip": "2.0.0.200",
    "net": 0,
    "subnet": 0,
    "universe": 0,
    "start_channel": 1,          # DMX channel (1-512) of the first pixel
    "cols": 1,
    "rows": 1,
    "layout": "RGB",
    "row_per_universe": False,   # True: each row starts a new universe at start_channel
    "serpentine": False,
    "flip_x": False,
    "flip_y": False,
    "brightness": 1.0,           # zone trim, multiplied by master
    "region": [0.0, 0.0, 1.0, 1.0],  # x, y, w, h on the canvas (0-1)
}

DEFAULT_CONFIG = {
    "bind_ip": "",               # local NIC to send from ("" = OS default)
    "config_version": CONFIG_VERSION,
    "fps": 60,                   # one of FPS_OPTIONS
    "brightness": 0.5,           # 0 = full black, 0.5 = unchanged, 1 = full white
    "contrast": 1.0,             # 1 = unchanged; >1 punchier, <1 flatter
    "hue": 30.0,                 # colourise hue (degrees) for RGB zones
    "tint": 0.0,                 # colour amount 0..1 for RGB zones (0 = white / original colour)
    "gamma": 2.2,
    "pan_speed": 0.15,           # canvas widths (or heights) per second
    "pan_dir": "left",
    "fit": "crop",
    "pattern_speed": 1.0,        # built-in patterns: time multiplier
    "pattern_scale": 1.0,        # built-in patterns: feature size
    "grayscale": True,           # convert all media to black & white (white-only bulbs)
    "canvas_w": 350,             # master canvas size; aspect should match the main array
    "canvas_h": 120,
    "media_folder": "media",
    "last_played": "",           # restored on startup (and after an auto-update restart)
    "auto_update": True,         # exe builds: check GitHub daily and install new releases
    "update_hour": 8,            # local hour of the daily check
    "last_update_check": "",     # YYYY-MM-DD of the last successful daily check
    "zones": [
        dict(DEFAULT_ZONE, name="Main Array", ip="2.0.0.200", net=0, subnet=3, universe=0,
             start_channel=1, cols=35, rows=12, layout="L", row_per_universe=True),
        dict(DEFAULT_ZONE, name="Example RGB pars (edit me)", enabled=False, ip="2.0.0.200",
             net=0, subnet=4, universe=0, start_channel=1, cols=4, rows=1, layout="DRGB",
             region=[0.0, 0.0, 1.0, 1.0]),
    ],
}


# ---------------------------------------------------------------- config ----
def clamp(v, lo, hi):
    return max(lo, min(hi, v))


def normalize_zone(z):
    out = dict(DEFAULT_ZONE)
    out.update({k: v for k, v in z.items() if k in DEFAULT_ZONE})
    out["net"] = clamp(int(out["net"]), 0, 127)
    out["subnet"] = clamp(int(out["subnet"]), 0, 15)
    out["universe"] = clamp(int(out["universe"]), 0, 15)
    out["start_channel"] = clamp(int(out["start_channel"]), 1, 512)
    out["cols"] = clamp(int(out["cols"]), 1, 512)
    out["rows"] = clamp(int(out["rows"]), 1, 512)
    lay = "".join(c for c in str(out["layout"]).upper() if c in LAYOUT_CHARS)
    out["layout"] = lay or "L"
    out["brightness"] = clamp(float(out["brightness"]), 0.0, 1.0)
    r = [float(v) for v in out["region"]][:4]
    r = (r + [0, 0, 1, 1])[:4]
    r[0], r[1] = clamp(r[0], 0, 0.999), clamp(r[1], 0, 0.999)
    r[2] = clamp(r[2], 0.001, 1 - r[0])
    r[3] = clamp(r[3], 0.001, 1 - r[1])
    out["region"] = r
    for k in ("enabled", "row_per_universe", "serpentine", "flip_x", "flip_y"):
        out[k] = bool(out[k])
    out["ip"] = str(out["ip"]).strip()
    out["name"] = str(out["name"])
    return out


def zone_problems(z):
    """Human-readable errors for a zone that would not fit DMX limits."""
    probs = []
    n = len(z["layout"])
    if z["row_per_universe"]:
        if z["start_channel"] - 1 + z["cols"] * n > 512:
            probs.append(f"{z['cols']} px x {n} ch from ch {z['start_channel']} overflows 512 in a row")
    if not z["ip"]:
        probs.append("no IP")
    else:
        try:
            socket.inet_aton(z["ip"])
        except OSError:
            probs.append(f"bad IP '{z['ip']}'")
    return probs


def normalize_config(c):
    out = copy.deepcopy(DEFAULT_CONFIG)
    out.update({k: v for k, v in c.items() if k in DEFAULT_CONFIG and k != "zones"})
    out["zones"] = [normalize_zone(z) for z in c.get("zones", out["zones"])]
    fps = clamp(float(out["fps"]), 1, MAX_FPS)
    out["fps"] = min(FPS_OPTIONS, key=lambda o: abs(o - fps))
    if int(c.get("config_version", 1)) < 2:  # brightness used to be a 0-1 dimmer
        out["brightness"] = 0.5
        out["fps"] = 60
    out["config_version"] = CONFIG_VERSION
    out["brightness"] = clamp(float(out["brightness"]), 0, 1)
    out["gamma"] = clamp(float(out["gamma"]), 0.2, 4.0)
    out["pan_speed"] = clamp(float(out["pan_speed"]), 0, 5)
    if out["pan_dir"] not in PAN_DIRS:
        out["pan_dir"] = "left"
    if out["fit"] not in FIT_MODES:
        out["fit"] = "crop"
    out["grayscale"] = bool(out["grayscale"])
    out["auto_update"] = bool(out["auto_update"])
    out["update_hour"] = clamp(int(out["update_hour"]), 0, 23)
    out["last_played"] = str(out["last_played"])
    out["last_update_check"] = str(out["last_update_check"])
    out["contrast"] = clamp(float(out["contrast"]), 0.0, 3.0)
    out["hue"] = float(out["hue"]) % 360
    out["tint"] = clamp(float(out["tint"]), 0.0, 1.0)
    out["pattern_speed"] = clamp(float(out["pattern_speed"]), 0.0, 4.0)
    out["pattern_scale"] = clamp(float(out["pattern_scale"]), 0.25, 4.0)
    out["canvas_w"] = clamp(int(out["canvas_w"]), 16, 4096)
    out["canvas_h"] = clamp(int(out["canvas_h"]), 16, 4096)
    return out


def load_config(path):
    if os.path.exists(path):
        try:
            with open(path, "r", encoding="utf-8") as f:
                return normalize_config(json.load(f))
        except (OSError, ValueError) as e:
            print(f"config error ({e}); using defaults", file=sys.stderr)
    return normalize_config({})


def save_config(cfg, path):
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(cfg, f, indent=2)
    os.replace(tmp, path)


# ---------------------------------------------------------------- Art-Net ----
def port_address(net, subnet, universe):
    """15-bit Art-Net port address: Net(7) | Sub-Net(4) | Universe(4)."""
    return ((net & 0x7F) << 8) | ((subnet & 0x0F) << 4) | (universe & 0x0F)


def split_port(addr):
    return (addr >> 8) & 0x7F, (addr >> 4) & 0x0F, addr & 0x0F


class ArtNetSender:
    def __init__(self, bind_ip=""):
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        self.bind_ip = ""
        self.rebind(bind_ip)
        self.seq = 1
        self.errors = {}

    def rebind(self, bind_ip):
        if bind_ip == self.bind_ip:
            return
        self.sock.close()
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        if bind_ip:
            try:
                self.sock.bind((bind_ip, 0))
            except OSError as e:
                print(f"can't bind {bind_ip}: {e}", file=sys.stderr)
        self.bind_ip = bind_ip

    def send(self, ip, port_addr, data):
        if len(data) % 2:
            data += b"\x00"
        if len(data) < 2:
            data = data.ljust(2, b"\x00")
        n = len(data)
        pkt = (b"Art-Net\x00" + struct.pack("<H", 0x5000) +
               bytes([0, 14, self.seq, 0, port_addr & 0xFF, (port_addr >> 8) & 0x7F,
                      (n >> 8) & 0xFF, n & 0xFF]) + bytes(data))
        try:
            self.sock.sendto(pkt, (ip, 6454))
            self.errors.pop(ip, None)
        except OSError as e:
            self.errors[ip] = str(e)

    def end_frame(self):
        self.seq = self.seq % 255 + 1


# ---------------------------------------------------------------- sources ----
def fit_frame(frame, w, h, mode):
    if mode == "crop":
        fh, fw = frame.shape[:2]
        target = w / h
        if fw / fh > target:
            nw = max(1, int(fh * target))
            x0 = (fw - nw) // 2
            frame = frame[:, x0:x0 + nw]
        else:
            nh = max(1, int(fw / target))
            y0 = (fh - nh) // 2
            frame = frame[y0:y0 + nh, :]
    return cv2.resize(frame, (w, h), interpolation=cv2.INTER_AREA)


class VideoSource:
    kind = "video"

    def __init__(self, path):
        self.path = path
        self.hw = False
        self.cap = None
        # Prefer GPU decoding (D3D11 / VAAPI / VideoToolbox via FFmpeg); fall back to CPU.
        try:
            cap = cv2.VideoCapture(path, cv2.CAP_FFMPEG,
                                   [cv2.CAP_PROP_HW_ACCELERATION, cv2.VIDEO_ACCELERATION_ANY])
            if cap.isOpened():
                self.cap = cap
                self.hw = int(cap.get(cv2.CAP_PROP_HW_ACCELERATION)) not in (0, int(cv2.VIDEO_ACCELERATION_NONE))
        except (cv2.error, AttributeError, TypeError):
            pass
        if self.cap is None:
            self.cap = cv2.VideoCapture(path)
        if not self.cap.isOpened():
            raise IOError(f"can't open video {os.path.basename(path)}")
        self.fit_key = None
        self.fitted = None
        fps = self.cap.get(cv2.CAP_PROP_FPS)
        self.dt = 1.0 / fps if fps and 1 < fps < 240 else 1 / 30
        self.acc = 0.0
        self.frame = None
        self._read()
        if self.frame is None:
            raise IOError(f"no frames in {os.path.basename(path)}")

    def _read(self, decode=True):
        """Advance one frame. decode=False skips colour conversion for frames we'd drop."""
        ok = self.cap.grab()
        if not ok:
            self.cap.set(cv2.CAP_PROP_POS_FRAMES, 0)
            ok = self.cap.grab()
        if ok and decode:
            ok, f = self.cap.retrieve()
            if ok:
                self.frame = f
                self.fit_key = None
        return ok

    def render(self, dt, cfg):
        self.acc += dt
        steps = 0
        while self.acc >= self.dt and steps < 4:
            self.acc -= self.dt
            steps += 1
        if self.acc > self.dt * 4:
            self.acc = 0.0
        for i in range(steps):  # only the last frame is converted; earlier ones are skipped
            self._read(decode=(i == steps - 1))
        key = (cfg["canvas_w"], cfg["canvas_h"], cfg["fit"])
        if key != self.fit_key or self.fitted is None:  # resize only when the frame changes
            self.fitted = fit_frame(self.frame, *key)
            self.fit_key = key
        return self.fitted

    def close(self):
        self.cap.release()


class PanSource:
    kind = "pan"

    def __init__(self, path):
        self.path = path
        img = cv2.imread(path, cv2.IMREAD_COLOR)
        if img is None:
            raise IOError(f"can't open image {os.path.basename(path)}")
        self.orig = img
        self.offset = 0.0
        self.key = None
        self.strip = None

    def _prepare(self, w, h, d):
        key = (w, h, d)
        if key == self.key:
            return
        ih, iw = self.orig.shape[:2]
        if d in ("left", "right"):
            strip = cv2.resize(self.orig, (max(1, int(iw * h / ih)), h), interpolation=cv2.INTER_AREA)
            while strip.shape[1] < w:
                strip = np.hstack([strip, strip])
        else:
            strip = cv2.resize(self.orig, (w, max(1, int(ih * w / iw))), interpolation=cv2.INTER_AREA)
            while strip.shape[0] < h:
                strip = np.vstack([strip, strip])
        self.strip, self.key = strip, key

    def render(self, dt, cfg):
        w, h, d = cfg["canvas_w"], cfg["canvas_h"], cfg["pan_dir"]
        self._prepare(w, h, d)
        sign = 1 if d in ("left", "up") else -1
        span = w if d in ("left", "right") else h
        self.offset += sign * cfg["pan_speed"] * span * dt
        axis = 1 if d in ("left", "right") else 0
        L = self.strip.shape[axis]
        o = int(self.offset) % L
        rolled = np.roll(self.strip, -o, axis=axis)
        return rolled[:, :w] if axis == 1 else rolled[:h, :]

    def close(self):
        pass


class PatternSource:
    kind = "pattern"

    def __init__(self, name):
        self.name = name
        self.path = PATTERN_PREFIX + name
        self.p = xi_patterns.PATTERNS[name]()

    def render(self, dt, cfg):
        W, H = cfg["canvas_w"], cfg["canvas_h"]
        self.p.step(dt, cfg["pattern_speed"])
        sc = cfg["pattern_scale"]
        z = next((z for z in cfg["zones"] if z["enabled"]), None)
        rows, cols = (z["rows"], z["cols"]) if z else (12, 35)
        if self.p.grid:
            v = self.p.render(rows, cols, sc)
            v = cv2.resize(np.ascontiguousarray(v, np.float32), (W, H), interpolation=cv2.INTER_NEAREST)
        else:
            # Smooth patterns: compute at 4x the bulb resolution (not full canvas), then upscale.
            # Bulbs average a 4x4 block each, so output is the same; the maths is ~6x cheaper.
            w2, h2 = min(W, max(16, cols * 4)), min(H, max(16, rows * 4))
            v = self.p.render(h2, w2, sc)
            if (w2, h2) != (W, H):
                v = cv2.resize(np.ascontiguousarray(v, np.float32), (W, H), interpolation=cv2.INTER_LINEAR)
        g = (np.clip(v, 0, 1) * 255).astype(np.uint8)
        return cv2.cvtColor(g, cv2.COLOR_GRAY2BGR)

    def close(self):
        pass


def display_name(entry):
    if entry.startswith(PATTERN_PREFIX):
        return "◆ " + entry[len(PATTERN_PREFIX):]
    return os.path.basename(entry)


def open_source(path):
    if path.startswith(PATTERN_PREFIX):
        name = path[len(PATTERN_PREFIX):]
        if name not in xi_patterns.PATTERNS:
            raise IOError(f"unknown pattern {name}")
        return PatternSource(name)
    ext = os.path.splitext(path)[1].lower()
    if ext in VIDEO_EXT:
        return VideoSource(path)
    if ext in IMAGE_EXT:
        return PanSource(path)
    raise IOError(f"unsupported file {os.path.basename(path)}")


def scan_media(folder):
    if not folder or not os.path.isdir(folder):
        return []
    return [os.path.abspath(os.path.join(folder, n)) for n in sorted(os.listdir(folder))
            if os.path.splitext(n)[1].lower() in VIDEO_EXT | IMAGE_EXT]


def test_grid(rows, cols, t):
    """Wiring check in zone space: row by row (pixel 1 full, rest dim), then column by column."""
    g = np.zeros((rows, cols, 3), np.uint8)
    n = rows + cols
    i = int(t / 0.6) % n
    if i < rows:
        g[i, :] = 90
        g[i, 0] = 255
        return g, f"row {i + 1}"
    g[:, i - rows] = 255
    return g, f"column {i - rows + 1}"


# ---------------------------------------------------------------- zones -----
def sample_zone(canvas, z):
    H, W = canvas.shape[:2]
    x, y, w, h = z["region"]
    x0, y0 = int(round(x * W)), int(round(y * H))
    x1, y1 = max(x0 + 1, int(round((x + w) * W))), max(y0 + 1, int(round((y + h) * H)))
    crop = canvas[y0:min(y1, H), x0:min(x1, W)]
    if crop.size == 0:
        return np.zeros((z["rows"], z["cols"], 3), np.uint8)
    return cv2.resize(crop, (z["cols"], z["rows"]), interpolation=cv2.INTER_AREA)


def look_lut(contrast, brightness):
    """Contrast around mid-grey, then brightness: 0 = black, 0.5 = unchanged, 1 = white."""
    x = (np.arange(256, dtype=np.float32) - 127.5) * contrast + 127.5
    x = np.clip(x, 0, 255)
    if brightness <= 0.5:
        x = x * (brightness / 0.5)
    else:
        x = x + (255 - x) * ((brightness - 0.5) / 0.5)
    return np.clip(np.round(x), 0, 255).astype(np.uint8)


def tint_color(hue, amount):
    """BGR of a full-brightness pixel at this hue / colour amount."""
    hsv = np.uint8([[[int(hue / 2) % 180, int(round(amount * 255)), 255]]])
    return tuple(int(v) for v in cv2.cvtColor(hsv, cv2.COLOR_HSV2BGR)[0, 0])


def colorize(img_bgr, hue, amount):
    """Blend toward a hue-tinted version that keeps each pixel's brightness."""
    if amount <= 0:
        return img_bgr
    v = cv2.cvtColor(img_bgr, cv2.COLOR_BGR2GRAY)
    hsv = np.dstack([np.full_like(v, int(hue / 2) % 180), np.full_like(v, int(round(amount * 255))), v])
    return cv2.cvtColor(hsv, cv2.COLOR_HSV2BGR)


def is_color_layout(layout):
    return any(ch in layout for ch in "RGBWA")


def build_lut(gamma):
    """Output gamma for the bulbs (0 stays 0, 255 stays 255)."""
    x = np.arange(256) / 255.0
    return np.clip((x ** gamma) * 255.0 + 0.5, 0, 255).astype(np.uint8)


def encode_pixels(grid_bgr, layout, lut):
    """rows x cols x 3 BGR -> rows x cols x len(layout) uint8 channel values."""
    g = lut[grid_bgr]
    b, gg, r = g[..., 0].astype(np.int16), g[..., 1].astype(np.int16), g[..., 2].astype(np.int16)
    w = np.minimum(np.minimum(r, gg), b)
    has_w = "W" in layout
    lum = cv2.cvtColor(np.ascontiguousarray(g), cv2.COLOR_BGR2GRAY).astype(np.int16)
    chans = []
    for ch in layout:
        if ch == "L":
            chans.append(lum)
        elif ch == "R":
            chans.append(r - w if has_w else r)
        elif ch == "G":
            chans.append(gg - w if has_w else gg)
        elif ch == "B":
            chans.append(b - w if has_w else b)
        elif ch == "W":
            chans.append(w)
        elif ch == "A":
            chans.append(np.minimum(r, gg * 2) // 2 + np.minimum(r, gg) // 2)
        elif ch == "D":
            chans.append(np.full_like(r, 255))
        else:
            chans.append(np.zeros_like(r))
    return np.clip(np.stack(chans, axis=2), 0, 255).astype(np.uint8)


def zone_patch(z, enc):
    """Yield (port_address, start_index0, bytes) writes for a zone's encoded pixels."""
    rows, cols, n = enc.shape
    if z["flip_x"]:
        enc = enc[:, ::-1]
    if z["flip_y"]:
        enc = enc[::-1, :]
    rows_data = []
    for r in range(rows):
        row = enc[r]
        if z["serpentine"] and r % 2 == 1:
            row = row[::-1]
        rows_data.append(row)
    base = port_address(z["net"], z["subnet"], z["universe"])
    start = z["start_channel"] - 1
    if z["row_per_universe"]:
        for r, row in enumerate(rows_data):
            yield base + r, start, row.tobytes()
        return
    # packed: pixels run on in order; a pixel never straddles a universe
    addr, ch = base, start
    buf = bytearray()
    buf_start = ch
    for row in rows_data:
        for px in row:
            if ch + n > 512:
                if buf:
                    yield addr, buf_start, bytes(buf)
                addr, ch, buf, buf_start = addr + 1, 0, bytearray(), 0
            buf += px.tobytes()
            ch += n
    if buf:
        yield addr, buf_start, bytes(buf)


def zone_universes(z):
    """List of port addresses a zone writes to (for display)."""
    n = len(z["layout"])
    base = port_address(z["net"], z["subnet"], z["universe"])
    if z["row_per_universe"]:
        return [base + r for r in range(z["rows"])]
    total = z["rows"] * z["cols"]
    addrs, ch = [base], z["start_channel"] - 1
    for _ in range(total):
        if ch + n > 512:
            addrs.append(addrs[-1] + 1)
            ch = 0
        ch += n
    return addrs


def fmt_port(a):
    net, sub, uni = split_port(a)
    return f"{net}:{sub}:{uni}"


# ---------------------------------------------------------------- engine ----
class Engine:
    def __init__(self, cfg, base_dir="."):
        self.cfg = cfg
        self.base_dir = base_dir
        self.net = ArtNetSender(cfg["bind_ip"])
        self.playlist = []
        self.index = 0
        self.source = None
        self.error = ""
        self.paused = False
        self.blackout = False
        self.test_mode = False
        self.test_t = 0.0
        self.test_label = ""
        self.canvas = np.zeros((cfg["canvas_h"], cfg["canvas_w"], 3), np.uint8)
        self.zone_grids = []
        self.packets_last_frame = 0
        self._lut_key = None
        self._look_key = None
        self.adjusted = self.canvas
        self._lut = None
        self.rescan()
        if cfg.get("last_played") in self.playlist:
            self.load(self.playlist.index(cfg["last_played"]))

    # media
    def media_dir(self):
        f = self.cfg["media_folder"]
        return f if os.path.isabs(f) else os.path.join(self.base_dir, f)

    def rescan(self):
        cur = self.playlist[self.index] if self.playlist else None
        self.playlist = [PATTERN_PREFIX + n for n in xi_patterns.PATTERNS] + scan_media(self.media_dir())
        if cur in self.playlist:
            self.index = self.playlist.index(cur)
        else:
            self.index = 0
            self.load(0)
        if not self.playlist:
            self.test_mode = True

    def load(self, i):
        if self.source:
            self.source.close()
        self.source = None
        self.error = ""
        if not self.playlist:
            return
        self.index = i % len(self.playlist)
        try:
            self.source = open_source(self.playlist[self.index])
            self.cfg["last_played"] = self.playlist[self.index]
            self.test_mode = False
        except IOError as e:
            self.error = str(e)

    def step(self, d):
        if self.playlist:
            self.load(self.index + d)

    def current_name(self):
        if self.test_mode:
            return "TEST PATTERN"
        if self.source:
            return display_name(self.source.path)
        return self.error or "no media"

    # frame
    def lut(self):
        key = self.cfg["gamma"]
        if key != self._lut_key:
            self._lut = build_lut(key)
            self._lut_key = key
        return self._lut

    def look(self):
        key = (self.cfg["contrast"], self.cfg["brightness"])
        if key != self._look_key:
            self._look = look_lut(*key)
            self._look_key = key
        return self._look

    def tick(self, dt):
        cfg = self.cfg
        self.net.rebind(cfg["bind_ip"])
        H, W = cfg["canvas_h"], cfg["canvas_w"]
        if not self.paused:
            if self.test_mode:
                self.test_t += dt
            elif self.source:
                try:
                    frame = self.source.render(dt, cfg)
                    if cfg["grayscale"]:
                        frame = cv2.cvtColor(cv2.cvtColor(frame, cv2.COLOR_BGR2GRAY), cv2.COLOR_GRAY2BGR)
                    self.canvas = frame
                except Exception as e:  # keep the show running
                    self.error = str(e)
        if self.canvas.shape[:2] != (H, W):
            self.canvas = cv2.resize(self.canvas, (W, H))
        self.adjusted = self.look()[self.canvas]  # contrast + brightness

        buffers = {}  # (ip, port) -> bytearray(512), used length
        self.zone_grids = []
        lut = self.lut()
        for z in cfg["zones"]:
            if not z["enabled"]:
                self.zone_grids.append(None)
                continue
            if self.test_mode:
                grid, self.test_label = test_grid(z["rows"], z["cols"], self.test_t)
            else:
                grid = sample_zone(self.adjusted, z)
            if cfg["tint"] > 0 and is_color_layout(z["layout"]) and not self.test_mode:
                grid = colorize(grid, cfg["hue"], cfg["tint"])
            if z["brightness"] < 1.0:
                grid = (grid.astype(np.float32) * z["brightness"]).astype(np.uint8)
            if self.blackout:
                grid = np.zeros_like(grid)
            self.zone_grids.append(grid)
            if zone_problems(z):
                continue
            enc = encode_pixels(grid, z["layout"], lut)
            if self.blackout:
                enc = np.zeros_like(enc)  # includes fixed D channels
            for addr, start, data in zone_patch(z, enc):
                key = (z["ip"], addr)
                entry = buffers.setdefault(key, [bytearray(512), 0])
                end = min(512, start + len(data))
                entry[0][start:end] = data[:end - start]
                entry[1] = max(entry[1], end)
        if self.blackout:
            # True blackout: full 512-channel zero frames to every universe any zone uses,
            # enabled or not, so no channel on the node is left holding an old value.
            for z in cfg["zones"]:
                if not zone_problems(z):
                    for addr in zone_universes(z):
                        buffers[(z["ip"], addr)] = [bytearray(512), 512]
            for v in buffers.values():
                v[0][:] = bytes(512)
                v[1] = 512
        for (ip, addr), (buf, used) in buffers.items():
            self.net.send(ip, addr, bytes(buf[:used]))
        self.net.end_frame()
        self.packets_last_frame = len(buffers)

    def preview_canvas(self):
        """Canvas as shown in the source preview (tinted when colour is in use)."""
        if self.cfg["tint"] > 0:
            return colorize(self.adjusted, self.cfg["hue"], self.cfg["tint"])
        return self.adjusted

    def all_dark(self):
        bo, self.blackout = self.blackout, True
        for _ in range(3):  # UDP: send a few times so one dropped packet can't leave lights on
            self.tick(0)
            time.sleep(0.02)
        self.blackout = bo


# ---------------------------------------------------------------- headless --
def main():
    import argparse
    p = argparse.ArgumentParser(description="XI Pattern Master engine (no window)")
    p.add_argument("--config", default=os.path.join(os.path.dirname(os.path.abspath(__file__)), "xi_config.json"))
    p.add_argument("--headless", action="store_true")
    p.add_argument("--test", action="store_true")
    p.add_argument("--seconds", type=float, default=0)
    a = p.parse_args()
    cfg = load_config(a.config)
    eng = Engine(cfg, os.path.dirname(os.path.abspath(a.config)))
    if a.test:
        eng.test_mode = True
    for z in cfg["zones"]:
        if z["enabled"]:
            u = zone_universes(z)
            print(f"{z['name']}: {z['ip']} {fmt_port(u[0])}..{fmt_port(u[-1])} "
                  f"{z['rows']}x{z['cols']} {z['layout']}  {'; '.join(zone_problems(z))}")
    t0 = last = nxt = time.perf_counter()
    try:
        while not a.seconds or time.perf_counter() - t0 < a.seconds:
            now = time.perf_counter()
            eng.tick(now - last)
            last = now
            nxt = max(nxt + 1.0 / cfg["fps"], now)
            time.sleep(max(0, nxt - time.perf_counter()))
    except KeyboardInterrupt:
        pass
    eng.all_dark()


if __name__ == "__main__":
    main()
