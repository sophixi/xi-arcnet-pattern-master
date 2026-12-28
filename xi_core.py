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
import math
import re
import os
import shutil
import socket
import struct
import sys
import threading
import time
from types import SimpleNamespace
import uuid

import cv2
import numpy as np

import xi_beat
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

# What a zone shows. "follow" samples its region of the main picture (the original behaviour).
LOOK_MODES = ["follow", "solid", "pattern", "media", "draw", "off"]
LOOK_LABELS = {"follow": "Follow main picture", "solid": "Solid colour", "pattern": "Pattern",
               "media": "Media file", "draw": "Words or drawing", "off": "Off"}
MAX_PIXEL_ROWS = 48
MAX_PIXEL_COLS = 1200
SCROLL_COLS_PER_SECOND = 8   # words and drawings scroll this many bulbs a second per 1 of speed
MAX_FADE = 10.0
# Where a pattern's colours show (XI Booking's src/lib/lighting.ts COLOR_BY): the brighter the light the further along
# the palette; spread left to right; bottom to top; one per bar; mixed light by light; all lights together, in turn
COLOR_BY = ["brightness", "across", "up", "bars", "mixed", "time"]
MAX_EXTRA_COLORS = 4
MIN_COLOR_EVERY = 0.5            # faster than this whole areas would flash
DEFAULT_LOOK = {
    "mode": "follow",
    "color": "#ffffff",          # solid colour, or the bright end of a pattern
    "color2": "#000000",         # the dark end of a pattern (black = pattern fades to off)
    "colors": [],                # up to 4 more colours for a pattern (Dec 28)
    "amounts": [],               # 1-5 for color and each of colors: how much of the pattern it gets
    "colorBy": "brightness",     # where each colour shows: see COLOR_BY
    "low": 0.0,                  # a pattern's darkest, 0-1 (above 0 it never goes dark), and its brightest
    "high": 1.0,
    "colorEvery": 0.0,           # seconds between colour changes (0 = the colours stay where they are)
    "colorBlend": "soft",        # "soft" fades from colour to colour, "hard" has clean edges
    "level": 1.0,                # 0-1 brightness of this look
    "pattern": "Noise",
    "speed": 1.0,
    "scale": 1.0,
    "turn": 0,                   # degrees clockwise the whole pattern is turned (Dec 28)
    "mirror": "none",            # "sides": the right half copies the left; "ends": the bottom copies the top; "both"
    "reverse": False,            # patterns that run in or out, or spin: the other way (Pattern.reverses)
    "offset": 1.0,               # patterns whose rows take turns: how far apart, 0 = all together (Pattern.offset)
    "media": "",                 # file name inside the media folder; still pictures: speed 0 = still, more = scroll
    "pixels": "",                # mode "draw": rows of digits 0-9 joined by "/" (made on Lighting → Live)
    "text": "",                  # the words the drawing was made from (shown only)
    "aim": "",                   # moving heads: a spot name, or 2-4 joined by "|" to sweep between ("" = Parked)
    "sweep": 0,                  # 0 hold the first spot, 1 slow, 2 very slow
    "haze": 0,                   # hazers: 0 off, 1 low, 2 medium, 3 high
    "switch": "keep",            # relay channels: "on", "off", "keep"
}

# Channel jobs (XI Booking's src/lib/lighting-fixtures.ts CHANNEL_JOBS). Zones made from XI Booking's light groups
# carry a list of channels, each with a job and (for held channels) a value, instead of layout letters.
CHANNEL_JOBS = ["red", "green", "blue", "white", "amber", "uv", "lime", "dimmer", "shutter", "pan", "panFine",
                "tilt", "tiltFine", "speed", "haze", "fan", "relay", "fixed"]
VALUE_JOBS = {"shutter", "speed", "fixed"}
MIX_JOBS = {"red", "green", "blue", "amber", "lime"}
JOB_LETTER = {"red": "R", "green": "G", "blue": "B", "white": "W", "amber": "A", "dimmer": "L", "uv": "L"}
HAZE_VALUES = [0, 80, 160, 255]
SWEEP_LEG_SECONDS = {1: 20.0, 2: 40.0}   # seconds to move from one spot to the next
PARKED = "Parked"
DEFAULT_AIM = (0.5, 0.0)
TEST_STEP_SECONDS = 0.6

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
    "id": "",                    # fixed id so scenes survive renames (made on first load)
    "area": "",                  # e.g. "Bar": groups zones on the Areas tab and in XI Booking
    "look": DEFAULT_LOOK,
    "channels": [],              # XI Booking light groups: [{"job", "value"}] per light (replaces layout)
    "map": None,                 # where each pixel really hangs, from XI Booking: {"rows", "cols", "xy": [[x, y]]}, 0-1
    "spots": {},                 # moving heads: spot name -> [[pan, tilt] per light], 0-1
    "source": "",                # "booking": made from an XI Booking group (it adds, changes and removes it)
}

# What XI Booking may change from a phone (Lighting → Boxes & zones, Dec 28). The rest of a zone (id, look, source,
# channels, spots) and of the settings (this PC's key, folders, scenes) never comes from there.
ZONE_SETUP_FIELDS = ["name", "area", "enabled", "ip", "net", "subnet", "universe", "start_channel", "cols", "rows", "layout",
                     "row_per_universe", "serpentine", "flip_x", "flip_y", "brightness", "region"]
SETTINGS_FIELDS = ["bind_ip", "fps", "brightness", "contrast", "grayscale", "hue", "tint", "gamma", "pattern_speed",
                   "pattern_scale", "pan_speed", "pan_dir", "fit", "canvas_w", "canvas_h", "beat_motion", "beat_nudge_ms",
                   "start_with_windows", "auto_update", "update_hour"]
SETUP_DONE_KEPT = 300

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
    "update_check_done": "",     # id of the last "Check for update" request from XI Booking that was handled
    "master_level": 1.0,         # output dimmer on every zone (after the look)
    "area_levels": {},           # area name -> 0-1 dimmer
    "scenes": [],                # [{id, name, fade, looks: {zone id: look}, renter_ok}]
    "current_scene": "",
    "start_with_windows": True,  # exe on Windows: start at login, minimised
    "booking_url": "https://app.factoryxi.club",  # XI Booking, for Lighting → Live on staff phones
    "booking_token": "",         # this PC's key after pairing (blank = not connected)
    "link_cache": {},            # the last state XI Booking sent, so a restart offline comes back the same
    "link_claim": 0,             # the last "Take back control" seen
    "setup_done": [],            # ids of the zone and settings changes from XI Booking already made here (newest last)
    "scenes_sent": False,        # local scenes offered to XI Booking once after pairing
    "beat_motion": True,         # while the CDJs are playing, patterns move with the beat (tempo + a push on each beat)
    "beat_nudge_ms": 0,          # beat sync: move the pulse later (+) or earlier (-) to line up with the room
    "local_ip": "",              # local backup page (Dec 18): the Wi-Fi address to listen on (blank = find it)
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


def new_id():
    return uuid.uuid4().hex[:12]


def normalize_color(c, default="#ffffff"):
    c = str(c or "").strip().lower()
    if len(c) == 7 and c[0] == "#":
        try:
            int(c[1:], 16)
            return c
        except ValueError:
            pass
    return default


def hex_to_bgr(c):
    c = normalize_color(c)
    return (int(c[5:7], 16), int(c[3:5], 16), int(c[1:3], 16))


def _amount(v):
    try:
        return int(clamp(round(float(v)), 1, 5))
    except (TypeError, ValueError, OverflowError):
        return 1


def normalize_look(look):
    """Any input as a valid look. Besides DEFAULT_LOOK's fields a look may have (Dec 28, all left out when unused):
    `wide` (a pattern drawn across the whole venue), `picks` (single lights showing something else), `lightLevels`
    (single lights' own brightness), and `steps` with `cycle`: a scene's timeline. A look with steps is otherwise the
    same as its first step. Same rules as XI Booking's src/lib/lighting.ts normalizeLook."""
    out = _picked_look(look)
    raw = look.get("steps") if isinstance(look, dict) else None
    steps = [{"look": _picked_look(st.get("look")), "loops": _whole(st.get("loops"), 1, 1, MAX_LOOPS)}
             for st in (raw if isinstance(raw, list) else [])[:MAX_STEPS] if isinstance(st, dict)]
    if not steps:
        return out
    own = sum(st["loops"] for st in steps)
    return dict(steps[0]["look"], steps=steps, cycle=_whole(look.get("cycle"), own, own, MAX_STEPS * MAX_LOOPS))


def _whole(v, default, lo, hi):
    try:
        return int(clamp(math.floor(float(v) + 0.5), lo, hi))
    except (TypeError, ValueError, OverflowError):
        return default


def _picked_look(look):
    """A look without a timeline: what one step holds."""
    out = _plain_look(look)
    if not isinstance(look, dict):
        return out
    picks, taken = [], set()
    for p in (look.get("picks") if isinstance(look.get("picks"), list) else [])[:MAX_PICKS]:
        if isinstance(p, dict) and isinstance(p.get("lights"), list):
            lights = sorted({n for n in p["lights"] if type(n) is int and 0 <= n < MAX_LIGHTS} - taken)
            taken.update(lights)
            if lights:
                picks.append({"lights": lights, "look": _plain_look(p.get("look"))})
    if picks:
        out["picks"] = picks
    levels = {}
    for k, v in (look.get("lightLevels") if isinstance(look.get("lightLevels"), dict) else {}).items():
        try:
            n, level = int(k), clamp(float(v), 0.0, 1.0)
        except (TypeError, ValueError):
            continue
        if 0 <= n < MAX_LIGHTS and level < 1:
            levels[str(n)] = level
    if levels:
        out["lightLevels"] = levels
    return out


def one_look(look):
    """The same look for every light, all the time: no timeline and no single lights."""
    return {k: v for k, v in look.items() if k in DEFAULT_LOOK or k == "wide"}


def step_index(loops, at, cycle):
    """Which step of a timeline is on `at` loops after it started. `loops` = how long each step stays, `cycle` = the
    whole scene's length: steps shorter than that play again until it ends, then everything starts over. The same as
    XI Booking's src/lib/lighting-timeline.ts blockAt."""
    left = max(0.0, at) % max(1, cycle) % max(1, sum(loops))
    for i, n in enumerate(loops):
        if left < n:
            return i
        left -= n
    return 0


def _plain_look(look):
    """One look, for every light alike."""
    out = dict(DEFAULT_LOOK)
    if isinstance(look, dict):
        out.update({k: v for k, v in look.items() if k in DEFAULT_LOOK})
    if out["mode"] not in LOOK_MODES:
        out["mode"] = "follow"
    out["color"] = normalize_color(out["color"], "#ffffff")
    out["color2"] = normalize_color(out["color2"], "#000000")
    try:
        out["level"] = clamp(float(out["level"]), 0.0, 1.0)
        out["speed"] = clamp(float(out["speed"]), 0.0, 4.0)
        out["scale"] = clamp(float(out["scale"]), 0.25, 4.0)
    except (TypeError, ValueError):
        out["level"], out["speed"], out["scale"] = 1.0, 1.0, 1.0
    try:
        out["turn"] = int(math.floor(float(out["turn"]) + 0.5)) % 360
        out["offset"] = clamp(float(out["offset"]), 0.0, 2.0)
    except (TypeError, ValueError, OverflowError):
        out["turn"], out["offset"] = 0, 1.0
    out["mirror"] = out["mirror"] if out["mirror"] in MIRRORS else "none"
    out["reverse"] = out["reverse"] is True
    try:
        out["high"] = clamp(float(out["high"]), 0.0, 1.0)
        out["low"] = clamp(float(out["low"]), 0.0, out["high"])
    except (TypeError, ValueError):
        out["low"], out["high"] = 0.0, 1.0
    if out["pattern"] not in xi_patterns.PATTERNS:
        out["pattern"] = "Noise"
    more = out["colors"] if isinstance(out["colors"], list) else []
    out["colors"] = [normalize_color(c, "#ffffff") for c in more[:MAX_EXTRA_COLORS]]
    amounts = out["amounts"] if isinstance(out["amounts"], list) else []
    out["amounts"] = [_amount(amounts[i]) if i < len(amounts) else 1 for i in range(1 + len(out["colors"]))]
    out["colorBy"] = out["colorBy"] if out["colorBy"] in COLOR_BY else "brightness"
    try:
        every = clamp(float(out["colorEvery"]), 0.0, 60.0)
    except (TypeError, ValueError):
        every = 0.0
    out["colorEvery"] = max(MIN_COLOR_EVERY, every) if every > 0 else (4.0 if out["colorBy"] == "time" else 0.0)
    out["colorBlend"] = "hard" if out["colorBlend"] == "hard" else "soft"
    out["media"] = os.path.basename(str(out["media"] or ""))
    out["pixels"] = normalize_pixels(out["pixels"])
    out["text"] = "".join(" " if ord(ch) < 32 or ord(ch) == 127 else ch for ch in str(out["text"] or ""))[:120]
    out["aim"] = "|".join([a.strip()[:30] for a in str(out["aim"] or "").split("|") if a.strip()][:4])
    try:
        out["sweep"] = int(clamp(round(float(out["sweep"])), 0, 2))
        out["haze"] = int(clamp(round(float(out["haze"])), 0, 3))
    except (TypeError, ValueError):
        out["sweep"], out["haze"] = 0, 0
    out["switch"] = out["switch"] if out["switch"] in ("on", "off") else "keep"
    if out["mode"] == "pattern" and look.get("wide") is True:
        out["wide"] = True
    return out


MAX_STEPS = 24          # looks in one zone's timeline
MAX_LOOPS = 64          # loops one of them can stay
LOOP_BEATS = 8          # a loop is two bars...
LOOP_SECONDS = 4.0      # ... or this long at 120 BPM, which is how the beat clock counts
MAX_PICKS = 16
MAX_LIGHTS = 128        # lights in a zone that can be set one by one
MAX_SECTIONS = 128
MAX_MAP_CELLS = 64
MAX_MAP_BARS = 4096     # on a venue-wide layout every light in the building counts as one
MAP_DETAIL = 2  # soft patterns, pictures and video are drawn this much finer than a layout's grid


def normalize_channels(chs):
    """A light's channels from XI Booking. `pixel` (Dec 17): which section of a pixel bar / multi-zone light the
    channel drives, from 1; 0 = the whole light."""
    out = []
    for c in (chs if isinstance(chs, list) else [])[:512]:
        c = c if isinstance(c, dict) else {}
        job = c.get("job") if c.get("job") in CHANNEL_JOBS else "fixed"
        try:
            value = int(clamp(round(float(c.get("value", 0) or 0)), 0, 255)) if job in VALUE_JOBS else 0
        except (TypeError, ValueError):
            value = 0
        try:
            pixel = int(clamp(int(c.get("pixel", 0) or 0), 0, MAX_SECTIONS))
        except (TypeError, ValueError):
            pixel = 0
        out.append({"job": job, "value": value, "pixel": pixel})
    return out


def channel_sections(channels):
    """How many sections each light has (1 for an ordinary light)."""
    return max([c.get("pixel", 0) for c in channels] + [1])


def zone_lights(z):
    """Lights in a zone made from XI Booking's lights: the zone is lights x sections pixels wide."""
    return max(1, z["cols"] // channel_sections(z["channels"])) if z.get("channels") else z["cols"]


def light_units(z):
    """The lights of a zone that can be set one by one, and the pixels each has: (0, 0) for a grid like the main array.
    A single light with sections counts them. The same as XI Booking's zone `lights`."""
    if z.get("channels"):
        n = zone_lights(z)
        return (n, z["cols"] // n) if n > 1 else (z["cols"], 1)
    return (z["cols"], 1) if z["rows"] == 1 else (0, 0)


VENUE_COLUMNS = 10  # a wall pattern across the whole venue has this many columns
VENUE = "\0venue"  # the "area" a venue-wide pattern is drawn on: no real one has this name


def venue_maps(venue, zones):
    """The whole venue on one grid (XI Booking's src/lib/lighting-picture.ts pictureForPc): zone id -> a layout like
    normalize_map's, for patterns that run across every area."""
    out = {}
    places = venue.get("zones") if isinstance(venue, dict) else None
    for z in zones if isinstance(places, dict) else []:
        at = places.get(z["id"])
        m = normalize_map(dict(venue, **at), z["rows"] * z["cols"]) if isinstance(at, dict) else None
        if m:
            out[z["id"]] = m
    return out


def fold_map(m, mirror):
    """A venue layout with one half taking the places of the other, across the middle."""
    def f(v, on):
        return round(1 - v, 4) if on and v > 0.5 else v
    return dict(m, xy=[[f(x, mirror in ("sides", "both")), f(y, mirror in ("ends", "both"))] for x, y in m["xy"]])


def normalize_map(m, pixels):
    """Where the lights hang (XI Booking's Lights → Layout; src/lib/lighting-layout.ts works it out for a whole area).
    `rows` x `cols` is the grid patterns are drawn on, `xy` each pixel's place on it: 0-1 across and down. Lights of
    one area share the grid, so a pattern runs across all of them. None = no layout: one pixel after another."""
    if not isinstance(m, dict) or not isinstance(m.get("xy"), list) or len(m["xy"]) != pixels:
        return None
    try:
        out = {"rows": int(clamp(int(m["rows"]), 1, MAX_MAP_CELLS)), "cols": int(clamp(int(m["cols"]), 1, MAX_MAP_CELLS)),
               "xy": [[clamp(float(x), 0.0, 1.0), clamp(float(y), 0.0, 1.0)] for x, y in m["xy"]]}
    except (TypeError, ValueError, KeyError, OverflowError):
        return None
    # Dec 28: the area's bars as lines of lights. `bars` x `len`, and each pixel's [bar, place along it]; bars run top to
    # bottom or left to right whichever end their first section is at. `gap` = the widest empty stretch, in cells.
    try:
        at = [[int(b), int(p)] for b, p in m["at"]]
        bars, length = int(m["bars"]), int(m["len"])
        if len(at) == pixels and 1 <= bars <= MAX_MAP_BARS and 1 <= length <= MAX_SECTIONS and all(
                0 <= b < bars and 0 <= p < length for b, p in at):
            out.update(bars=bars, len=length, at=at)
        out["gap"] = [clamp(float(g), 1.0, float(MAX_MAP_CELLS)) for g in m["gap"]][:2]
        if len(out["gap"]) != 2 or not all(np.isfinite(g) for g in out["gap"]):
            out["gap"] = [1.0, 1.0]
    except (TypeError, ValueError, KeyError, OverflowError):
        out["gap"] = [1.0, 1.0]
    return out


def light_places(z, rows, cols):
    """For a pattern's colours: every pixel's x and y (0-1), its bar and a number of its own, as rows x cols arrays
    (1 x pixels for a zone with a layout). One bar on its own counts light by light."""
    m = z.get("map")
    if not m:
        r, c = np.mgrid[0:rows, 0:cols]
        return c / max(1, cols - 1), r / max(1, rows - 1) if rows > 1 else np.full((rows, cols), 0.5), c if rows == 1 else r, r * 1000 + c
    xy = np.asarray(m["xy"], np.float64)[None]
    at = np.asarray(m.get("at") or [[i, 0] for i in range(xy.shape[1])])[None]
    unit = at[..., 1] if m.get("bars") == 1 else at[..., 0]
    return xy[..., 0], xy[..., 1], unit, at[..., 0] * 1000 + at[..., 1]


MIRRORS = ("none", "sides", "ends", "both")
TURN_LANES = 8  # patterns that run along bars, turned: this many lines across the area


def mirror_places(m, mirror):
    """For each pixel of a layout, the pixel whose place it takes: with "sides" the right half copies the left, with
    "ends" the bottom copies the top. The nearest pixel to the mirrored spot (the first, when two are as near)."""
    xy = np.asarray(m["xy"], np.float64)
    want = xy.copy()
    for k, on in ((0, mirror in ("sides", "both")), (1, mirror in ("ends", "both"))):
        if on:
            want[:, k] = np.where(xy[:, k] > 0.5 + 1e-6, 1 - xy[:, k], xy[:, k])
    d = ((want[:, None] - xy[None]) ** 2).sum(axis=2)
    return np.floor(d * 1e6 + 0.5).argmin(axis=1)


def turn_places(x, y, rows, cols, turn):
    """A picture turned `turn` degrees clockwise over a rows x cols area: where each place (0-1) falls on the picture
    (0-1), and the rows and columns the picture needs to cover the whole area."""
    a = math.radians(turn)
    ca, sa = round(math.cos(a), 9), round(math.sin(a), 9)
    px, py = (x - 0.5) * (cols - 1), (y - 0.5) * (rows - 1)
    ex, ey = (cols - 1) * abs(ca) + (rows - 1) * abs(sa), (cols - 1) * abs(sa) + (rows - 1) * abs(ca)
    u = np.clip((px * ca + py * sa) / ex + 0.5, 0, 1) if ex > 1e-6 else np.full_like(px, 0.5)
    v = np.clip((py * ca - px * sa) / ey + 0.5, 0, 1) if ey > 1e-6 else np.full_like(px, 0.5)
    return u, v, int(math.floor(ey + 0.5)) + 1, int(math.floor(ex + 0.5)) + 1


def bar_lines(m):
    """For patterns that run from bar to bar instead of along each bar: are the bars upright, how many steps there are
    from one side to the other, and the step each pixel is on. Bars that hang above each other share a step."""
    xy, bar = np.asarray(m["xy"], np.float64), np.asarray(m["at"])[:, 0]
    size = np.array([[np.ptp(xy[bar == b, k]) for k in (0, 1)] for b in np.unique(bar)]).sum(axis=0)
    upright = bool(size[1] * (m["rows"] - 1) > size[0] * (m["cols"] - 1))
    k = 0 if upright else 1
    n = int(math.floor(((m["cols"], m["rows"])[k] - 1) / max(1.0, m["gap"][k]) + 0.5)) + 1
    return upright, n, nearest_cell(xy[:, k], n)


def wall_places(z, rows, cols):
    """Where every pixel is for xi_patterns.WallPattern: arrays a, y, p, k and low (rows x cols; 1 x pixels with a
    layout) and n, the columns of bars. Bars lying flat count from left to right, as if the wall were on its side.
    Without bars, every column of lights is a bar; in a single line of lights the middle counts as the top, the sides
    as the bottom."""
    m = z.get("map")
    if m and m.get("len", 1) > 1 and m["bars"] > 1:
        xy, at = np.asarray(m["xy"], np.float64), np.asarray(m["at"])
        upright, n, k = bar_lines(m)
        a, y = (xy[:, 0], xy[:, 1]) if upright else (xy[:, 1], xy[:, 0])
        p, bar = at[:, 1] / (m["len"] - 1), at[:, 0]
        low = np.zeros(len(p), int)
        for b in np.unique(bar):  # one row of bars reaches past the middle: there the right half answers the left
            on = y[bar == b]
            low[bar == b] = a[bar == b].mean() > 0.5 if np.ptp(on) > 0.5 else on.mean() > 0.5
        a, y, p, k, low = (v[None] for v in (a, y, p, k, low))
    else:
        a, y, _, _ = light_places(z, rows, cols)
        a, y = a.astype(np.float64), y.astype(np.float64)
        n, down = (m["cols"], m["rows"]) if m else (cols, rows)
        if n == 1:
            a, y, n, down = y, a, down, n
        if z.get("area") == VENUE:  # the grid is finer than the lights: one bar at a time would leave most of it dark
            n = min(n, VENUE_COLUMNS)
        k = nearest_cell(a, n)
        low = (y > 0.5 if down > 1 else a > 0.5).astype(int)
        if down == 1:
            y = np.abs(2 * a - 1)
        p = y
    return {"a": a, "y": y, "p": p, "k": k, "low": low}, n


def nearest_cell(v, n):
    return np.floor(np.asarray(v, np.float64) * (n - 1) + 0.5).astype(int)


def map_sample(grid, m):
    """The colour of each pixel of a zone with a layout: 1 x pixels x 3, the nearest cell of `grid`."""
    rows, cols = grid.shape[:2]
    xy = np.asarray(m["xy"], np.float64)
    c = np.floor(xy[:, 0] * (cols - 1) + 0.5).astype(int)
    r = np.floor(xy[:, 1] * (rows - 1) + 0.5).astype(int)
    return np.ascontiguousarray(grid[r, c])[None, ...]


def normalize_spots(spots):
    out = {}
    for name, aims in (spots if isinstance(spots, dict) else {}).items():
        lst = []
        for a in (aims if isinstance(aims, list) else [])[:512]:
            try:
                lst.append([clamp(float(a[0]), 0.0, 1.0), clamp(float(a[1]), 0.0, 1.0)])
            except (TypeError, ValueError, IndexError):
                lst.append(list(DEFAULT_AIM))
        out[str(name)[:30]] = lst
    return out


def normalize_pixels(v):
    """A drawing as XI Booking sends it (src/lib/lighting-pixels.ts normalizePixels): digits only, at most 48 rows of
    1200, every row the same length. "" = empty."""
    if not isinstance(v, str) or not v:
        return ""
    rows = ["".join(ch for ch in r if "0" <= ch <= "9")[:MAX_PIXEL_COLS] for r in v.split("/")[:MAX_PIXEL_ROWS]]
    width = max([len(r) for r in rows] + [0])
    if not width:
        return ""
    return "/".join(r.ljust(width, "0") for r in rows)


def pixels_array(pixels):
    """A drawing as a float array 0-1 (rows x cols); None when empty."""
    norm = normalize_pixels(pixels)
    if not norm:
        return None
    return np.array([[int(ch) for ch in r] for r in norm.split("/")], np.float32) / 9.0


def drawing_frame(pixels, rows, cols, scroll_cols):
    """One frame of a drawing on the zone (same as XI Booking's preview, src/lib/lighting-preview.ts drawingFrame):
    still drawings sit in the middle; scrolling ones come in from the right and leave on the left, with a blank zone's
    width between repeats."""
    src = pixels_array(pixels)
    out = np.zeros((rows, cols), np.float32)
    if src is None:
        return out
    h, w = src.shape
    top = (rows - h) // 2
    span = w + cols
    shift = cols - (int(scroll_cols) % span) if scroll_cols > 0 else (cols - w) // 2
    for r in range(rows):
        sr = r - top
        if not 0 <= sr < h:
            continue
        c0, c1 = max(0, shift), min(cols, shift + w)
        if c1 > c0:
            out[r, c0:c1] = src[sr, c0 - shift:c1 - shift]
    return out


def still_image(path, rows, cols):
    """A picture fitted inside the zone, whole and centred, black around it (Lighting → Live, Image, still)."""
    img = cv2.imread(path, cv2.IMREAD_COLOR)
    if img is None:
        raise IOError(f"can't open image {os.path.basename(path)}")
    ih, iw = img.shape[:2]
    k = min(cols / iw, rows / ih)
    w, h = max(1, round(iw * k)), max(1, round(ih * k))
    small = cv2.resize(img, (w, h), interpolation=cv2.INTER_AREA)
    out = np.zeros((rows, cols, 3), np.uint8)
    y, x = (rows - h) // 2, (cols - w) // 2
    out[y:y + h, x:x + w] = small
    return out


def normalize_scene(sc):
    sc = sc if isinstance(sc, dict) else {}
    looks = sc.get("looks") if isinstance(sc.get("looks"), dict) else {}
    try:
        fade = clamp(float(sc.get("fade", 2.0)), 0.0, MAX_FADE)
    except (TypeError, ValueError):
        fade = 2.0
    return {
        "id": str(sc.get("id") or new_id()),
        "name": str(sc.get("name") or "Scene")[:60],
        "fade": fade,
        "looks": {str(k): normalize_look(v) for k, v in looks.items()},
        "renter_ok": bool(sc.get("renter_ok", False)),
        "beat": xi_beat.normalize_beat(sc["beat"]) if isinstance(sc.get("beat"), dict) else None,
    }


def is_white_only(layout):
    return not any(ch in layout for ch in "RGBWA")


def is_strobe(look):
    """The look flashes (same rule as XI Booking's src/lib/lighting.ts isStrobe)."""
    if any(is_strobe(x["look"]) for k in ("steps", "picks") for x in look.get(k, ())):
        return True
    if look["mode"] != "pattern" or look["level"] == 0:
        return False
    if look["pattern"] in ("Static", "Lightning"):
        return True
    return look["pattern"] in ("Sparkle", "Scanner", "Theater Chase", "Heartbeat", "Bar Chase") and look["speed"] >= 2


def area_names(zones):
    """Areas in zone order, each once ("" = zones with no area)."""
    seen = []
    for z in zones:
        if z["area"] not in seen:
            seen.append(z["area"])
    return seen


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
    out["id"] = str(out["id"] or "").strip() or new_id()
    out["area"] = str(out["area"] or "").strip()[:40]
    out["look"] = normalize_look(out["look"])
    out["channels"] = normalize_channels(out["channels"])
    out["spots"] = normalize_spots(out["spots"])
    out["source"] = "booking" if out["source"] == "booking" else ""
    if out["channels"]:
        out["layout"] = "".join(JOB_LETTER.get(c["job"], "0") for c in out["channels"])
        out["rows"], out["row_per_universe"], out["serpentine"], out["flip_y"] = 1, False, False, False
    out["map"] = normalize_map(out["map"], out["cols"]) if out["channels"] else None
    return out


def zone_problems(z):
    """Human-readable errors for a zone that would not fit DMX limits."""
    probs = []
    n = len(z["layout"])
    if z["row_per_universe"] or z.get("channels"):
        units = zone_lights(z)
        if z["start_channel"] - 1 + units * n > 512:
            probs.append(f"{units} {'lights' if z.get('channels') else 'px'} x {n} ch from ch {z['start_channel']} overflows 512 in a row")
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
    out["update_check_done"] = str(out.get("update_check_done", ""))[:60]
    out["contrast"] = clamp(float(out["contrast"]), 0.0, 3.0)
    out["hue"] = float(out["hue"]) % 360
    out["tint"] = clamp(float(out["tint"]), 0.0, 1.0)
    out["pattern_speed"] = clamp(float(out["pattern_speed"]), 0.0, 4.0)
    out["pattern_scale"] = clamp(float(out["pattern_scale"]), 0.25, 4.0)
    out["canvas_w"] = clamp(int(out["canvas_w"]), 16, 4096)
    out["canvas_h"] = clamp(int(out["canvas_h"]), 16, 4096)
    out["master_level"] = clamp(float(out["master_level"]), 0.0, 1.0)
    lv = out["area_levels"] if isinstance(out["area_levels"], dict) else {}
    out["area_levels"] = {str(k): clamp(float(v), 0.0, 1.0) for k, v in lv.items()}
    out["scenes"] = [normalize_scene(sc) for sc in (out["scenes"] if isinstance(out["scenes"], list) else [])]
    out["current_scene"] = str(out["current_scene"] or "")
    out["start_with_windows"] = bool(out["start_with_windows"])
    out["booking_url"] = str(out["booking_url"] or "").strip().rstrip("/")
    out["booking_token"] = str(out["booking_token"] or "").strip()
    out["link_cache"] = out["link_cache"] if isinstance(out["link_cache"], dict) else {}
    out["link_claim"] = int(out["link_claim"] or 0)
    out["scenes_sent"] = bool(out["scenes_sent"])
    done = out["setup_done"] if isinstance(out["setup_done"], list) else []
    out["setup_done"] = [str(x)[:60] for x in done][-SETUP_DONE_KEPT:]
    ip = str(out.get("local_ip") or "").strip()
    out["local_ip"] = ip if re.fullmatch(r"\d{1,3}(\.\d{1,3}){3}", ip) else ""
    out["beat_motion"] = out.get("beat_motion") is not False
    try:
        out["beat_nudge_ms"] = int(clamp(round(float(out["beat_nudge_ms"])), -300, 300))
    except (TypeError, ValueError):
        out["beat_nudge_ms"] = 0
    seen = set()
    for z in out["zones"]:  # duplicated ids (copied zones) get a new one
        if z["id"] in seen:
            z["id"] = new_id()
        seen.add(z["id"])
    return out


BAD_CONFIG = (ValueError, TypeError, AttributeError, KeyError)  # what a damaged settings file can raise


def read_config(path):
    """A settings file, checked. Raises when it can't be read or isn't one of ours."""
    for wait in (0.2, 0.5, 1.0, None):  # another program (antivirus) can hold the file for a moment
        try:
            with open(path, "r", encoding="utf-8") as f:
                raw = json.load(f)
            break
        except FileNotFoundError:
            raise
        except OSError:
            if wait is None:
                raise
            time.sleep(wait)
    if not isinstance(raw, dict) or not set(raw) & set(DEFAULT_CONFIG) or not isinstance(raw.get("zones", []), list):
        raise ValueError("not an XI Pattern Master settings file")
    return normalize_config(raw)


def load_config(path):
    """The app's settings. A copy of the last good file is kept beside it (.backup), and used when the file is
    damaged (the PC lost power while saving): starting from nothing would lose the zones and the XI Booking key. The
    damaged file is kept as .damaged."""
    if not os.path.exists(path):
        return normalize_config({})
    try:
        cfg = read_config(path)
        _copy(path, path + ".backup")
        return cfg
    except (OSError, *BAD_CONFIG) as e:
        print(f"config error ({e}); trying the backup", file=sys.stderr)
        _copy(path, path + ".damaged")
    try:
        return read_config(path + ".backup")
    except (OSError, *BAD_CONFIG) as e:
        print(f"no usable backup ({e}); using defaults", file=sys.stderr)
    return normalize_config({})


def _copy(src, dst):
    try:
        shutil.copyfile(src, dst)
    except OSError as e:
        print(f"couldn't copy {os.path.basename(src)}: {e}", file=sys.stderr)


def save_config(cfg, path):
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(cfg, f, indent=2)
    os.replace(tmp, path)


# ---------------------------------------------------------------- Art-Net ----
def port_address(net, subnet, universe):
    """15-bit Art-Net port address: Net(7) | Sub-Net(4) | Universe(4)."""
    return ((net & 0x7F) << 8) | ((subnet & 0x0F) << 4) | (universe & 0x0F)


def usable_ip(ip):
    """A full IPv4 address (inet_aton alone also takes "2.200")."""
    return bool(re.fullmatch(r"\d{1,3}(\.\d{1,3}){3}", ip)) and all(int(n) <= 255 for n in ip.split("."))


def usable_zone_id(zid):
    return isinstance(zid, str) and bool(re.fullmatch(r"[A-Za-z0-9_-]{1,40}", zid))


def play_name(entry):
    """A playlist entry as XI Booking names it: "pattern:Noise" or a file's name."""
    return entry if entry.startswith(PATTERN_PREFIX) else os.path.basename(entry)


def split_port(addr):
    return (addr >> 8) & 0x7F, (addr >> 4) & 0x0F, addr & 0x0F


BIND_RETRY = 5.0        # seconds between tries at a local address that isn't there yet


class ArtNetSender:
    def __init__(self, bind_ip=""):
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        self.bind_ip = ""
        self.retry_bind_at = None
        self.rebind(bind_ip)
        self.seq = 1
        self.errors = {}

    def rebind(self, bind_ip):
        if bind_ip == self.bind_ip and (self.retry_bind_at is None or time.monotonic() < self.retry_bind_at):
            return
        self.sock.close()
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        if bind_ip:
            try:
                self.sock.bind((bind_ip, 0))
                self.retry_bind_at = None
            except OSError as e:  # the lighting port isn't up yet (the PC just started, cable out): try again soon
                print(f"can't bind {bind_ip}: {e}", file=sys.stderr)
                self.retry_bind_at = time.monotonic() + BIND_RETRY
        else:
            self.retry_bind_at = None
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


ARTNET_PORT = 6454
MAX_BOXES = 128         # boxes watched and reported
POLL_EVERY = 10.0       # seconds between Art-Net polls
ANSWER_FRESH = 25.0     # a box that answered within this many seconds counts as answering


def artpoll_packet():
    return b"Art-Net\x00" + struct.pack("<H", 0x2000) + bytes([0, 14, 0, 0])


def parse_artpoll_reply(pkt):
    """(ip, short name) from an ArtPollReply, or None."""
    if len(pkt) < 44 or not pkt.startswith(b"Art-Net\x00") or struct.unpack("<H", pkt[8:10])[0] != 0x2100:
        return None
    ip = ".".join(str(b) for b in pkt[10:14])
    name = pkt[26:44].split(b"\x00")[0].decode("ascii", "replace").strip()
    return ip, name


def parse_artpoll_outputs(pkt):
    """Port addresses the box's DMX outputs are set to, from an ArtPollReply (same fields as below). A box set to
    the wrong universe is the usual reason a run stays dark (Dec 17: Pknight CR011R single-universe boxes)."""
    if len(pkt) < 194 or not pkt.startswith(b"Art-Net\x00") or struct.unpack("<H", pkt[8:10])[0] != 0x2100:
        return []
    net, sub = pkt[18] & 0x7F, pkt[19] & 0x0F
    return [(net << 8) | (sub << 4) | (pkt[190 + i] & 0x0F) for i in range(min(4, pkt[173] or 4)) if pkt[174 + i] & 0x80]


def parse_artpoll_merging(pkt):
    """Port addresses the box says it is MERGING (two or more Art-Net sources on one output), from an
    ArtPollReply: NetSwitch @18, SubSwitch @19, NumPorts @173, PortTypes @174-177 (bit 7 = output),
    GoodOutputA @182-185 (bit 3 = merging), SwOut @190-193. A box with many ports sends several replies."""
    if len(pkt) < 194 or not pkt.startswith(b"Art-Net\x00") or struct.unpack("<H", pkt[8:10])[0] != 0x2100:
        return []
    net, sub = pkt[18] & 0x7F, pkt[19] & 0x0F
    out = []
    for i in range(min(4, pkt[173] or 4)):
        if pkt[174 + i] & 0x80 and pkt[182 + i] & 0x08:
            out.append((net << 8) | (sub << 4) | (pkt[190 + i] & 0x0F))
    return out


SCAN_SECONDS = 5.0             # how long Find boxes listens for answers
SCAN_ASK_AT = (0.0, 1.5, 3.0)  # it asks three times: UDP can drop one, and boxes wait up to a second to answer


def parse_box(pkt, sender=""):
    """Everything Find boxes shows about one box, from an ArtPollReply. None for anything else, and for other
    lighting programs answering the poll (a style that isn't "node" and no DMX outputs)."""
    got = parse_artpoll_reply(pkt)
    if not got:
        return None
    ip = got[0] if got[0] != "0.0.0.0" else sender
    outputs = parse_artpoll_outputs(pkt)
    style = pkt[200] if len(pkt) > 200 else 0
    if not ip or (style != 0 and not outputs):
        return None
    return {
        "ip": ip,
        "name": got[1][:18],
        "longName": pkt[44:108].split(b"\x00")[0].decode("ascii", "replace").strip()[:64],
        "outputs": outputs,
        "rdm": bool(pkt[23] & 0x02),  # Status1 bit 1: the box can do RDM
        "mac": pkt[201:207].hex() if len(pkt) >= 207 and any(pkt[201:207]) else "",
    }


def address_to(ip):
    """The address of this PC's own that Windows sends from to reach `ip` ("" = no way there). Nothing is sent."""
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.connect((ip, ARTNET_PORT))
        return s.getsockname()[0]
    except OSError:
        return ""
    finally:
        s.close()


def local_addresses():
    """This PC's IPv4 addresses, without 127.x. The name lookup can miss one (Dec 28: it listed no 2.x address on a PC
    whose lights were working), so the one it uses towards the lighting network is asked for as well."""
    try:
        got = socket.gethostbyname_ex(socket.gethostname())[2]
    except OSError:
        got = []
    return [a for a in dict.fromkeys([address_to("2.0.0.200"), *got]) if a and not a.startswith("127.")]


class NodeWatcher:
    """Asks each Art-Net box "are you there?" (ArtPoll) and records which ones answer.

    Replies come back to port 6454, so this binds it (shared, so another Art-Net program
    on the same PC still works). If it can't, box health shows as unknown; output is unaffected."""

    def __init__(self, port=ARTNET_PORT):
        self.port = port
        self.ok = False
        self.seen = {}        # ip -> (monotonic time, name)
        self.asked = {}       # ip -> first poll time with no answer since
        self.last_poll = -1e9
        self.merge_seen = {}  # (ip, port address) -> last time the box said that output is merging
        self.out_seen = {}    # (ip, port address) -> last time the box said one of its outputs is set to it
        self.scan = None      # Find boxes while it runs (start_scan)
        try:
            self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
            self.sock.bind(("", port))
            self.port = self.sock.getsockname()[1]  # port 0 (tests) = whichever was free
            self.sock.setblocking(False)
            self.ok = True
        except OSError as e:
            print(f"box health off: can't listen on {port}: {e}", file=sys.stderr)

    def tick(self, ips, now=None):
        if not self.ok:
            return
        now = time.monotonic() if now is None else now
        for _ in range(4 * MAX_BOXES):
            try:
                pkt, addr = self.sock.recvfrom(1024)
            except (BlockingIOError, OSError):
                break
            self._scan_heard(pkt, addr[0])
            got = parse_artpoll_reply(pkt)
            if got:
                ip = got[0] if got[0] in ips else addr[0]
                self.seen[ip] = (now, got[1])
                self.asked.pop(ip, None)
                for a in parse_artpoll_merging(pkt):
                    self.merge_seen[(ip, a)] = now
                for a in parse_artpoll_outputs(pkt):
                    self.out_seen[(ip, a)] = now
        if now - self.last_poll >= POLL_EVERY:
            self.last_poll = now
            for ip in ips:
                try:
                    self.sock.sendto(artpoll_packet(), (ip, self.port))
                    self.asked.setdefault(ip, now)
                except OSError:
                    pass

    # ---- Find boxes: ask the whole network, not only the boxes this app already sends to ----
    def start_scan(self, scan_id, ips, addresses=local_addresses):
        """Broadcast "who's there?" and collect answers for SCAN_SECONDS. scan_tick() runs it; it never blocks, so
        the lights keep their frame rate."""
        self._close_scan()
        sc = {"id": scan_id, "ips": list(ips), "found": {}, "asked": 0, "start": None, "socks": [], "sent": False,
              "addrs": None, "error": "" if self.ok else "port 6454 is in use by another program on the lighting PC"}
        self.scan = sc

        def look_up():  # a name lookup can take a moment: never on the thread that sends the lights
            sc["addrs"] = addresses()

        threading.Thread(target=look_up, daemon=True).start()

    def _close_scan(self):
        for s in (self.scan or {}).get("socks", []):
            s.close()
        self.scan = None

    def _scan_heard(self, pkt, sender):
        sc = self.scan
        box = parse_box(pkt, sender) if sc else None
        if not box or box["ip"] in (sc["addrs"] or []):
            return
        b = sc["found"].setdefault(box["ip"], {**box, "outputs": set(), "macs": set()})
        b["outputs"].update(box["outputs"])  # a box with many outputs answers once per four
        b["rdm"] = b["rdm"] or box["rdm"]
        if box["mac"]:
            b["macs"].add(box["mac"])

    def _scan_ask(self, sc):
        # The 2.x broadcast leaves by the lighting port. 255.255.255.255 from each of the PC's addresses also reaches
        # a box still on its factory address (Windows would otherwise send it out of one port only).
        targets = [(self.sock, "2.255.255.255"), (self.sock, "255.255.255.255")] + [(self.sock, ip) for ip in sc["ips"]]
        targets += [(s, "255.255.255.255") for s in sc["socks"]]
        for sock, ip in targets:
            try:
                sock.sendto(artpoll_packet(), (ip, self.port))
                sc["sent"] = True
            except OSError:
                pass

    def scan_tick(self, now=None):
        """Moves a running scan along. Returns its result once, when it finishes; None otherwise."""
        sc = self.scan
        if not sc:
            return None
        now = time.monotonic() if now is None else now
        if sc["start"] is None:
            sc["start"] = now
        if not sc["error"]:
            if sc["addrs"] is None and now - sc["start"] < 3:
                return None  # still looking up this PC's addresses
            if "from" not in sc:
                sc["from"] = now
                sc["addrs"] = sc["addrs"] or []
                for a in sc["addrs"]:
                    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                    try:
                        s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
                        s.setblocking(False)
                        s.bind((a, 0))
                        sc["socks"].append(s)
                    except OSError:
                        s.close()
            for s in sc["socks"]:  # a few boxes answer the port that asked instead of 6454
                for _ in range(16):
                    try:
                        pkt, addr = s.recvfrom(1024)
                    except (BlockingIOError, OSError):
                        break
                    self._scan_heard(pkt, addr[0])
            t = now - sc["from"]
            if sc["asked"] < len(SCAN_ASK_AT) and t >= SCAN_ASK_AT[sc["asked"]]:
                sc["asked"] += 1
                self._scan_ask(sc)
            if t < SCAN_SECONDS:
                return None
            if not sc["sent"]:
                sc["error"] = "the lighting PC couldn't send on any network port"
        addrs = sc["addrs"] or []
        out = {
            "id": sc["id"],
            "error": sc["error"],
            # does this PC have an address on the lighting network? None = couldn't tell
            "onNetwork": any(a.startswith("2.") for a in addrs) if addrs else None,
            "boxes": [{"ip": b["ip"], "name": b["name"], "longName": b["longName"], "rdm": b["rdm"],
                       "outputs": [fmt_port(a) for a in sorted(b["outputs"])][:MAX_BOXES], "shared": len(b["macs"]) > 1}
                      for b in sorted(sc["found"].values(), key=lambda b: tuple(int(n) for n in b["ip"].split(".")))][:MAX_BOXES],
        }
        self._close_scan()
        return out

    def status(self, ip, now=None):
        """"answering", "not answering" or "unknown"."""
        if not self.ok:
            return "unknown"
        now = time.monotonic() if now is None else now
        t = self.seen.get(ip)
        if t and now - t[0] <= ANSWER_FRESH:
            return "answering"
        if ip in self.asked and now - self.asked[ip] >= ANSWER_FRESH - POLL_EVERY:
            return "not answering"
        return "unknown"

    def box_report(self, ip, now=None):
        """What XI Booking's Lights page shows for a box: health, its own name, the universes its outputs are set to,
        and any it is merging (two senders)."""
        now = time.monotonic() if now is None else now
        fresh = POLL_EVERY * 2 + 1
        return {
            "ip": ip,
            "from": address_to(ip),  # which of this PC's addresses it sends from: shows a wrong network port
            "health": self.status(ip, now),
            "name": (self.seen.get(ip) or (0, ""))[1][:18],
            "outputs": sorted(fmt_port(a) for (i, a), t in self.out_seen.items() if i == ip and now - t <= fresh),
            "merging": sorted(fmt_port(a) for (i, a), t in self.merge_seen.items() if i == ip and now - t <= fresh),
        }

    def merging(self, now=None):
        """{ip: [port addresses]} the boxes reported as merging two sources in the last poll or two."""
        now = time.monotonic() if now is None else now
        out = {}
        for (ip, a), t in self.merge_seen.items():
            if now - t <= POLL_EVERY * 2 + 1:
                out.setdefault(ip, []).append(a)
        return {ip: sorted(v) for ip, v in out.items()}

    def close(self):
        self._close_scan()
        if self.ok:
            self.sock.close()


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
        self.wall = None  # what a WallPattern draws from, for a (rows, cols)

    def wall_of(self, rows, cols):
        if self.wall is None or self.wall[0] != (rows, cols):
            s, n = wall_places({}, rows, cols)
            self.wall = ((rows, cols), SimpleNamespace(**s, d=np.abs(2 * s["a"] - 1), n=n, flip=False))
        return self.wall[1]

    def render(self, dt, cfg, pattern_dt=None):
        W, H = cfg["canvas_w"], cfg["canvas_h"]
        self.p.step(dt if pattern_dt is None else pattern_dt, cfg["pattern_speed"])
        sc = cfg["pattern_scale"]
        z = next((z for z in cfg["zones"] if z["enabled"]), None)
        rows, cols = (z["rows"], z["cols"]) if z else (12, 35)
        wall = isinstance(self.p, xi_patterns.WallPattern)
        if self.p.grid or wall:
            v = self.p.render(self.wall_of(rows, cols), sc) if wall else self.p.render(rows, cols, sc)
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


def encode_jobs(grid_bgr, channels, lut, aims, haze, relay):
    """1 x (lights x sections) x 3 BGR -> 1 x lights x len(channels) bytes, each channel driven by its job.

    Lights with sections (pixel bars; `pixel` on a channel, Dec 17): each light takes `sections` neighbouring
    pixels of the grid, a section channel uses its own pixel, and a whole-light channel (master dimmer, strobe)
    uses the light's average.

    Colour lights mix the colour (white taken out when there's a white channel) and hold any dimmer at full;
    lights with no colour mix put the brightness on the dimmer (or on white/UV when there's no dimmer).
    Pan/tilt come from `aims` (pan, tilt per light, 0-1), haze and fan from `haze` 0-3, relays from `relay`.
    Shutter, move speed and anything else are held at the value XI Booking gave them."""
    secs = channel_sections(channels)
    g = lut[grid_bgr]
    rows, cols = g.shape[:2]
    lights = max(1, cols // secs)
    lum_all = cv2.cvtColor(np.ascontiguousarray(g), cv2.COLOR_BGR2GRAY)
    g = g[:, :lights * secs].reshape(rows, lights, secs, 3).astype(np.int16)
    lum_all = lum_all[:, :lights * secs].reshape(rows, lights, secs).astype(np.int16)
    jobs = {c["job"] for c in channels}
    mix = bool(jobs & MIX_JOBS)
    has_w = "white" in jobs
    shape = (rows, lights)

    def per(c, arr):
        """This channel's slice: its own section, or the light's average for a whole-light channel."""
        p = c.get("pixel", 0)
        if p and p <= secs:
            return arr[..., p - 1]
        return np.round(arr.mean(axis=2)).astype(np.int16) if secs > 1 else arr[..., 0]

    B, G, R = g[..., 0], g[..., 1], g[..., 2]
    W = np.minimum(np.minimum(R, G), B) if mix and has_w else None
    full = np.full(shape, 255, np.int16)
    zero = np.zeros(shape, np.int16)
    pan = np.array([a[0] for a in aims], np.float64).reshape(shape) if aims else np.full(shape, DEFAULT_AIM[0])
    tilt = np.array([a[1] for a in aims], np.float64).reshape(shape) if aims else np.full(shape, DEFAULT_AIM[1])
    pan16 = np.clip(np.round(pan * 65535), 0, 65535).astype(np.int32)
    tilt16 = np.clip(np.round(tilt * 65535), 0, 65535).astype(np.int32)
    chans = []
    for c in channels:
        job = c["job"]
        r, gg, b, lum = per(c, R), per(c, G), per(c, B), per(c, lum_all)
        w = per(c, W) if W is not None else None
        if job in ("red", "green", "blue"):
            v = {"red": r, "green": gg, "blue": b}[job]
            chans.append(v - w if w is not None else v)
        elif job == "white":
            chans.append(w if w is not None else (full if "dimmer" in jobs else lum))
        elif job == "amber":
            chans.append(np.minimum(r, gg * 2) // 2 + np.minimum(r, gg) // 2 if mix else zero)
        elif job == "uv":
            chans.append(zero if mix else (full if "dimmer" in jobs else lum))
        elif job == "lime":
            chans.append(zero)
        elif job == "dimmer":
            chans.append(full if mix else lum)
        elif job == "pan":
            chans.append((pan16 >> 8).astype(np.int16))
        elif job == "panFine":
            chans.append((pan16 & 255).astype(np.int16))
        elif job == "tilt":
            chans.append((tilt16 >> 8).astype(np.int16))
        elif job == "tiltFine":
            chans.append((tilt16 & 255).astype(np.int16))
        elif job in ("haze", "fan"):
            chans.append(np.full(shape, HAZE_VALUES[int(clamp(haze, 0, 3))], np.int16))
        elif job == "relay":
            chans.append(full if relay else zero)
        else:  # shutter (held open), move speed, anything else: the profile's value
            chans.append(np.full(shape, c["value"], np.int16))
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
    total = zone_lights(z) if z.get("channels") else z["rows"] * z["cols"]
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
MEDIA_RETRY = 3.0       # seconds before a missing or broken media file is tried again
RELEASE_FRAMES = 3      # dark frames sent to a universe no zone uses any more (UDP can drop one)


WATCH_FPS = 10
MAX_WATCH_FRAMES = 20


def autopilot_step(index, beats, loops, scenes):
    """Autopilot after `beats` beats of scene number `index`: the scene now and the beats it has had."""
    each = loops * LOOP_BEATS
    n = int(beats // each)
    return (index + n) % scenes, beats - n * each


def same_content(a, b):
    """Two looks that show the same thing with other settings (brightness, colour, speed)."""
    key = {"pattern": "pattern", "draw": "pixels", "media": "media"}.get(a["mode"])
    return bool(key) and a["mode"] == b["mode"] and a[key] == b[key]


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
        self.test_zone = None     # index: "Test this zone" lights only that zone with the test grid
        self.area_frames = {}     # this frame's pattern pictures, shared by an area's lights with a layout
        # what patterns' colour changes count by, the same for every zone so areas change together: seconds, and (in
        # Beat sync's areas) seconds bent to the beat, where half a second is one beat
        self.colour_clock = self.beat_clock = 0.0
        self.bar_steps = {}       # zone id -> (its layout, bar_lines)
        self.walls = {}      # wall_of: (zone id, mirror, flip) -> what it was made from, and the places
        self.mirrors = {}         # (zone id, mirror) -> (its layout, mirror_places)
        self.zone_src = {}        # (zone id, slot) -> (key, pattern or media source)
        self.fades = {}           # zone id -> {"from": look, "t": seconds done, "dur": seconds}
        self.bad_media = {}       # path -> when to try a missing or broken file again (monotonic seconds)
        self.live = {}            # (ip, port address) -> channels this app has been sending there
        self.releasing = {}       # universes no zone uses any more: (ip, port address) -> dark frames still to send
        self.nodes = NodeWatcher()
        self.clock = time.time    # wall clock for XI Booking's Test and aim pad (seconds)
        # {"zone", "id", "start", "until", "light", "channel"}: Lights → Test on XI Booking. light None = each in turn
        # (Test); light k = blink light k (Find and check, Dec 17); light k + channel c = only that channel at full.
        self.remote_test = None
        self.extra_ips = []       # boxes saved in XI Booking with no zone on them yet: polled for health too
        self.remote_aim = None    # {"zone", "light", "pan", "tilt", "until"}: the aim pad on XI Booking
        self.relay_state = {}     # zone id -> last on/off, so "keep" holds it
        self.sweep_t = {}         # zone id -> seconds into a sweep between spots
        self.beat = dict(xi_beat.DEFAULT_BEAT)
        self.beat_tracker = xi_beat.BeatTracker()
        self.beat_listener = None
        # Dec 28
        self.venue = {}          # zone id -> its lights on the grid the whole venue shares (venue_maps)
        self.venue_folds = {}    # (zone id, mirror) -> (its layout, fold_map)
        self.wide_src = {}       # what a venue-wide picture is made of -> its pattern, one for every zone showing it
        self.started = {}        # zone id -> beat_clock when its look began, for timelines
        self.scene_start = 0.0   # the same for the scene: zones that come back to it join where it is
        self.autopilot = None    # see set_autopilot
        self._pilot_pos = None
        self.flash = None        # {"zones": {zone id: lights or None = all}, "until": mono()}: the board's Flash
        self.watch = None        # {"ip", "port", "until": mono()}: the live channel view on XI Booking
        self.watch_frames = []   # what went out there since the last report, WATCH_FPS a second
        self._watch_next = 0.0
        self.handed_over = False # a console runs the lights: send nothing at all
        self.mono = time.monotonic
        self.pattern_dt = None   # this tick's pattern time step (beat-locked when the CDJs play)
        self._beat_pos = None
        self.rescan()
        if cfg.get("last_played") in self.playlist:
            self.load(self.playlist.index(cfg["last_played"]))

    def listen_for_beats(self):
        """Start hearing the DJ booth (the app does this; the self-test doesn't)."""
        if self.beat_listener is None:
            self.beat_listener = xi_beat.BeatListener(self.beat_tracker)

    def motion_dt(self, dt):
        """How far patterns move this tick. Normally dt. While the CDJs are playing (and
        Beat motion is on) it follows the beat clock instead: the tempo sets the speed
        (normal speed at 120 BPM) and each beat gives the motion a push. Only while Beat sync
        is on, and only in its areas (see in_beat)."""
        b = self.beat
        self.beat_tracker.nudge = self.cfg.get("beat_nudge_ms", 0) / 1000.0
        on = b["on"] and self.cfg.get("beat_motion", True)  # XI Booking's Beat sync switch (or a scene) turns it on
        pos = self.beat_tracker.beats() if on else None
        prev, self._beat_pos = self._beat_pos, pos
        if pos is None or prev is None:
            return dt
        d = pos - prev
        if d < 0 or d > 2:  # a jump (deck change, long gap): don't lurch
            return dt
        return d * 60.0 / xi_beat.MOTION_REF_BPM

    def in_beat(self, z):
        b = self.beat
        return b["on"] and (not b["areas"] or z["area"] in b["areas"])

    def beat_factor(self, z):
        """Brightness factor for beat sync (1 when off or the zone's area isn't in it)."""
        b = self.beat
        if not b["on"] or (b["areas"] and z["area"] not in b["areas"]):
            return 1.0
        return xi_beat.beat_level(b, self.beat_tracker.phase(b["bar"]))

    def aims_for(self, z, look, dt):
        """Pan and tilt (0-1) per light of a moving-head zone: the aim pad, else the look's spot or sweep, else Parked."""
        n = zone_lights(z)
        spots = z.get("spots") or {}

        def spot(name):
            a = spots.get(name) or spots.get(PARKED) or []
            return [tuple(a[min(i, len(a) - 1)]) if a else DEFAULT_AIM for i in range(n)]

        names = [x for x in look["aim"].split("|") if x in spots] if look["aim"] else []
        if len(names) >= 2 and look["sweep"] in SWEEP_LEG_SECONDS:
            leg = SWEEP_LEG_SECONDS[look["sweep"]]
            t = self.sweep_t.get(z["id"], 0.0) + dt
            self.sweep_t[z["id"]] = t % (leg * len(names))
            k = int(t // leg) % len(names)
            f = (1 - np.cos(np.pi * ((t % leg) / leg))) / 2  # ease in and out
            a, b = spot(names[k]), spot(names[(k + 1) % len(names)])
            aims = [(a[i][0] + (b[i][0] - a[i][0]) * f, a[i][1] + (b[i][1] - a[i][1]) * f) for i in range(n)]
        else:
            aims = spot(names[0] if names else PARKED)
        ra = self.remote_aim
        if ra and ra["zone"] == z["id"] and self.clock() < ra["until"]:
            for i in range(n):
                if ra["light"] < 0 or ra["light"] == i:
                    aims[i] = (ra["pan"], ra["tilt"])
        return aims

    def test_grid_for(self, z):
        """Lights → Test: each light white in turn, then all white; None when no test is running for this zone.
        Find and check: only light k, blinking twice a second (lights count left to right, as XI Booking lists them;
        a reversed chain is flipped on the way out, so the right light blinks)."""
        rt = self.remote_test
        now = self.clock()
        if not rt or rt["zone"] != z["id"] or now >= rt["until"]:
            return None
        if not z["channels"]:  # a zone made by hand: the same rows-then-columns test as this app's Test this zone
            return test_grid(z["rows"], z["cols"], now - rt["start"])[0]
        n = zone_lights(z)
        s = channel_sections(z["channels"])
        grid = np.zeros((1, z["cols"], 3), np.uint8)
        k = rt.get("light")
        if k is not None:
            if 0 <= k < n and rt.get("channel") is None and (now - rt["start"]) % 0.5 < 0.3:
                grid[0, k * s:(k + 1) * s] = 255
            return grid
        step = int((now - rt["start"]) // TEST_STEP_SECONDS)
        if step < n:
            grid[0, step * s:(step + 1) * s] = 255  # light 1 first (all its sections); a reversed chain is flipped on the way out (zone_patch)
        else:
            grid[:] = 255
        return grid

    def channel_check_for(self, z):
        """Find and check's channel step: (light, channel) to drive alone at full, or None."""
        rt = self.remote_test
        if not rt or rt["zone"] != z["id"] or self.clock() >= rt["until"]:
            return None
        k, c = rt.get("light"), rt.get("channel")
        if k is None or c is None or not (0 <= k < zone_lights(z)) or not (0 <= c < len(z["channels"])):
            return None
        return k, c

    # media
    def media_dir(self):
        f = self.cfg["media_folder"]
        return f if os.path.isabs(f) else os.path.join(self.base_dir, f)

    def rescan(self):
        self.bad_media.clear()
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

    def current_entry(self):
        return self.playlist[self.index] if self.playlist else ""

    def current_name(self):
        if self.test_mode:
            return "TEST PATTERN"
        if self.source:
            return display_name(self.source.path)
        return self.error or "no media"

    # Autopilot
    def set_autopilot(self, pilot, keep=(), beat=None):
        """Go through scenes without anyone touching anything. `pilot` = {"scenes", "loops", "bpm"} or None = off; `keep` =
        zones someone set by hand, left alone; `beat` = Beat sync for scenes without their own. New settings for the
        same scenes carry on where it was."""
        ids = [s for s in (pilot or {}).get("scenes") or [] if self.scene(s)]
        if not ids:
            self.autopilot = None
            return
        now = self.autopilot
        on = now["scenes"][now["index"]] if now else None
        same = on in ids
        self.autopilot = {"scenes": ids, "index": ids.index(on) if same else 0, "beats": now["beats"] if same else 0.0,
                          "loops": _whole(pilot.get("loops"), 8, 1, MAX_LOOPS), "keep": set(keep),
                          "beat": beat, "bpm": clamp(float(pilot.get("bpm") or 120), 30.0, 300.0)}

    def autopilot_scene(self):
        a = self.autopilot
        return a["scenes"][a["index"]] if a else ""

    def run_autopilot(self, dt):
        """On to the next scene when this one's time is up: counted on the DJ's beat when it's heard, else at the
        tapped tempo."""
        pos = self.beat_tracker.beats()
        prev, self._pilot_pos = self._pilot_pos, pos
        a = self.autopilot
        if not a:
            return
        heard = pos is not None and prev is not None and 0 <= pos - prev <= 2
        beats = pos - prev if heard else dt * a["bpm"] / 60
        index, a["beats"] = autopilot_step(a["index"], a["beats"] + beats, a["loops"], len(a["scenes"]))
        if index != a["index"]:
            a["index"] = index
            self.apply_scene(a["scenes"][index], keep=a["keep"], beat=a["beat"])

    # zone looks
    def _zone_source(self, zid, slot, key, make):
        cur = self.zone_src.get((zid, slot))
        if cur and cur[0] == key:
            return cur[1]
        if cur and hasattr(cur[1], "close"):
            cur[1].close()
        src = make()
        self.zone_src[(zid, slot)] = (key, src)
        return src

    def render_look(self, z, look, slot, dt):
        """rows x cols x 3 BGR for one look of one zone (before trims and dimmers). A zone with a layout draws the
        look on its area's grid, then each pixel takes the colour where it hangs."""
        rows, cols = z["rows"], z["cols"]
        mode = look["mode"]
        place = z.get("map") if mode in ("follow", "draw", "media") else None
        if place:
            k = 1 if mode == "draw" else MAP_DETAIL
            rows, cols = (1 if place["rows"] == 1 else place["rows"] * k), (1 if place["cols"] == 1 else place["cols"] * k)
        color_zone = not is_white_only(z["layout"])
        if mode == "follow":
            grid = sample_zone(self.adjusted, dict(z, rows=rows, cols=cols))
            if self.cfg["tint"] > 0 and color_zone:
                grid = colorize(grid, self.cfg["hue"], self.cfg["tint"])
        elif mode == "off":
            return np.zeros((rows, cols, 3), np.uint8)
        elif mode == "solid":
            c = hex_to_bgr(look["color"]) if color_zone else (255, 255, 255)
            grid = np.empty((rows, cols, 3), np.uint8)
            grid[:] = c
        elif mode == "pattern":
            if look.get("wide") and z["id"] in self.venue:
                m = self.venue_place(z["id"], look["mirror"])
                grid = self.render_pattern(dict(z, area=VENUE, map=m), dict(look, mirror="none"), slot, dt)
                return grid.reshape(rows, cols, 3)
            return self.render_pattern(z, look, slot, dt)
        elif mode == "draw":
            st = self._zone_source(z["id"], slot, ("draw", look["pixels"]), lambda: {"scroll": 0.0})
            st["scroll"] += dt * look["speed"] * SCROLL_COLS_PER_SECOND
            v = drawing_frame(look["pixels"], rows, cols, st["scroll"] if look["speed"] > 0 else 0)[..., None]
            hi = np.array(hex_to_bgr(look["color"]) if color_zone else (255, 255, 255), np.float32)
            grid = np.clip(hi * v + 0.5, 0, 255).astype(np.uint8)
        else:  # media
            path = os.path.join(self.media_dir(), look["media"]) if look["media"] else ""
            if time.monotonic() < self.bad_media.get(path, 0.0):
                return np.zeros((rows, cols, 3), np.uint8)
            try:
                still = os.path.splitext(path)[1].lower() in IMAGE_EXT and look["speed"] <= 0
                if still:
                    grid = self._zone_source(z["id"], slot, ("still", path, rows, cols), lambda: still_image(path, rows, cols))
                    grid = grid.copy()
                else:
                    src = self._zone_source(z["id"], slot, ("media", path), lambda: open_source(path))
                    w, h = max(16, cols * 4), max(16, rows * 4)
                    frame = src.render(dt, dict(self.cfg, canvas_w=w, canvas_h=h,
                                                pan_speed=(self.cfg["pan_speed"] or 0.15) * max(look["speed"], 0.0)))
                    grid = cv2.resize(frame, (cols, rows), interpolation=cv2.INTER_AREA)
            except Exception as e:  # missing file etc: dark, show keeps running
                self.error = f"{z['name']}: {e}"
                self.bad_media[path] = time.monotonic() + MEDIA_RETRY  # not on every frame: opening is slow
                return np.zeros((rows, cols, 3), np.uint8)
        if place:
            grid = map_sample(grid, place)
        if look["level"] < 1.0:
            grid = (grid.astype(np.float32) * look["level"]).astype(np.uint8)
        return grid

    def step_now(self, look, start):
        """The look a timeline that began at `start` is on; any other look is itself."""
        steps = look.get("steps")
        if not steps:
            return look
        return steps[step_index([st["loops"] for st in steps], (self.beat_clock - start) / LOOP_SECONDS, look["cycle"])]["look"]

    def timeline_start(self):
        """Now, for a timeline that begins now: on the nearest beat when the DJ's beat is followed."""
        p = self._beat_pos
        return self.beat_clock - ((p - math.floor(p + 0.5)) * 60.0 / xi_beat.MOTION_REF_BPM if p is not None else 0.0)

    def render_zone(self, z, look, slot, dt, start):
        """render_look with everything a look can hold: its timeline, then single lights and their own brightness."""
        look = self.step_now(look, start)
        grid = self.render_look(z, look, slot, dt)
        picks, levels = look.get("picks", ()), look.get("lightLevels", {})
        n, per = light_units(z)
        if not n or not (picks or levels):
            return grid
        grid = np.array(grid)
        for k, p in enumerate(picks):
            own = self.render_look(z, p["look"], f"{slot}/{k}", dt)
            for i in p["lights"]:
                if i < n:
                    grid[0, i * per:(i + 1) * per] = own[0, i * per:(i + 1) * per]
        for i, level in levels.items():
            at = slice(int(i) * per, (int(i) + 1) * per)
            grid[0, at] = (grid[0, at].astype(np.float32) * level).astype(np.uint8)
        return grid

    def flashed(self, z, grid):
        """The board's Flash: the lights held down at full white (times the master), until let go or time runs out."""
        fl = self.flash
        if not fl or z["id"] not in fl["zones"] or self.mono() >= fl["until"]:
            return grid
        full, lights = int(255 * self.cfg["master_level"]), fl["zones"][z["id"]]
        n, per = light_units(z)
        if lights is None or not n:
            return np.full_like(grid, full)
        grid = np.array(grid)
        for i in lights:
            if 0 <= i < n:
                grid[0, i * per:(i + 1) * per] = full
        return grid

    def venue_place(self, zid, mirror):
        """A zone's lights on the venue's grid, mirrored; worked out again only when the venue changes."""
        m = self.venue[zid]
        if mirror == "none":
            return m
        had = self.venue_folds.get((zid, mirror))
        if had is None or had[0] is not m:
            had = self.venue_folds[(zid, mirror)] = (m, fold_map(m, mirror))
        return had[1]

    def _wide_source(self, key, name, cls):
        """The pattern behind a venue-wide picture. It belongs to no zone, so it carries on when some areas change, and
        the same pattern with new settings starts from where the last one was."""
        p = self.wide_src.get(key)
        if p is None:
            same = [q for (n, _), q in self.wide_src.items() if n == name]
            p = self.wide_src[key] = copy.deepcopy(same[-1]) if same else cls()
        return p

    def mirrored(self, z, mirror):
        """mirror_places for a zone, worked out again only when its layout changes."""
        key = (z["id"], mirror)
        had = self.mirrors.get(key)
        if had is None or had[0] is not z["map"]:
            had = self.mirrors[key] = (z["map"], mirror_places(z["map"], mirror))
        return had[1]

    def lines_of(self, z):
        """bar_lines for a zone, worked out again only when its layout changes."""
        had = self.bar_steps.get(z["id"])
        if had is None or had[0] is not z["map"]:
            had = self.bar_steps[z["id"]] = (z["map"], bar_lines(z["map"]))
        return had[1]

    def wall_of(self, z, mirror, flip):
        """What a WallPattern draws from, kept until the zone's layout or size changes."""
        key = (z["id"], mirror, flip)
        same = (z.get("map"), z["rows"], z["cols"])
        had = self.walls.get(key)
        if had is None or had[0][0] is not same[0] or had[0][1:] != same[1:]:
            s, n = wall_places(z, z["rows"], z["cols"])
            if mirror != "none":
                if z.get("map"):
                    f = self.mirrored(z, mirror)
                    s = {name: v[:, f] for name, v in s.items()}
                else:
                    r, c = np.mgrid[0:z["rows"], 0:z["cols"]]
                    r = np.minimum(r, z["rows"] - 1 - r) if mirror in ("ends", "both") else r
                    c = np.minimum(c, z["cols"] - 1 - c) if mirror in ("sides", "both") else c
                    s = {name: v[r, c] for name, v in s.items()}
            if flip:
                s.update(y=1 - s["y"], p=1 - s["p"])
            had = self.walls[key] = (same, SimpleNamespace(**s, d=np.abs(2 * s["a"] - 1), n=n, flip=flip))
        return had[1]

    def render_pattern(self, z, look, slot, dt):
        """render_look for a pattern: its brightness per light, then the look's colours."""
        place, turn, mirror = z.get("map"), look["turn"], look["mirror"]
        cls = xi_patterns.PATTERNS[look["pattern"]]
        x, y, unit, cell = light_places(z, z["rows"], z["cols"])
        at = np.asarray(place["at"])[None] if place and place.get("len", 1) > 1 else None
        if mirror != "none":  # a light on the copying half takes the place, bar and colour of the one it copies
            if place:
                f = self.mirrored(z, mirror)
                x, y, unit, cell = x[:, f], y[:, f], unit[:, f], cell[:, f]
                at = at[:, f] if at is not None else None
            else:
                r, c = np.mgrid[0:z["rows"], 0:z["cols"]]
                r = np.minimum(r, z["rows"] - 1 - r) if mirror in ("ends", "both") else r
                c = np.minimum(c, z["cols"] - 1 - c) if mirror in ("sides", "both") else c
                x, y, unit, cell = x[r, c], y[r, c], unit[r, c], cell[r, c]
        # On bars, a pattern that runs along them goes one of four ways (Dec 27: in between it fell to pieces on five
        # columns of bars): 0 and 180 along every bar, 90 and 270 from bar to bar.
        lines = bool(cls.along and at is not None)
        flip = cls.wall and int((turn + 45) // 90) % 4 == 2
        way = int((turn + 45) // 90) % 4 if lines and cls.turns else 0
        across = way % 2 == 1
        gap = tuple(place["gap"]) if place else (1.0, 1.0)
        if across:
            upright, cols, c = self.lines_of(z)
            c = c[self.mirrored(z, mirror)] if mirror != "none" else c
            c = (cols - 1 - c if (way == 1) == upright else c)[None]  # clockwise: from down to left, from right to down
            rows, r = 1, np.zeros_like(c)
        elif lines:
            rows, cols = place["bars"], place["len"]
            r, c = at[..., 0], at[..., 1]
            if way == 2:
                r, c = rows - 1 - r, cols - 1 - c
        elif cls.wall:
            rows, cols, r, c = 0, 0, None, None  # no grid
        else:
            rows, cols = (place["rows"], place["cols"]) if place else (z["rows"], z["cols"])
            u, v = x, y
            if turn:
                a = math.radians(turn)
                ca, sa = abs(math.cos(a)), abs(math.sin(a))
                gap = (gap[0] * ca + gap[1] * sa, gap[0] * sa + gap[1] * ca)
                u, v, rows, cols = turn_places(x, y, rows, cols, turn)
                if cls.along and turn % 180:
                    rows = min(rows, TURN_LANES)
            if place and not cls.grid:
                rows, cols = (1 if rows == 1 else rows * MAP_DETAIL), (1 if cols == 1 else cols * MAP_DETAIL)
            r, c = nearest_cell(v, rows), nearest_cell(u, cols)
        wide = z["area"] == VENUE  # one picture everywhere, so it can't move to the beat in some areas only
        in_beat = self.pattern_dt is not None and (self.beat["on"] if wide else self.in_beat(z))
        # lights of one area with a layout and the same pattern share one picture, so it runs across all of them
        shared = (z["area"], slot, rows, cols, look["pattern"], look["speed"], look["scale"], turn, look["reverse"], look["offset"]) if place else None
        if wide:
            shared = (look["pattern"], shared[2:])
        v = self.area_frames.get(shared) if place else None
        source = lambda: self._wide_source(shared, look["pattern"], cls) if wide else self._zone_source(z["id"], slot, ("pattern", look["pattern"]), cls)
        if cls.wall:  # worked out light by light; the area shares the clock instead of a picture
            clock = v
            if clock is None:
                p = source()
                p.step(self.pattern_dt if in_beat else dt, look["speed"])
                clock = p.t
                if place:
                    self.area_frames[shared] = clock
            draw = cls.__new__(cls)
            draw.t = clock
            v = np.clip(draw.render(self.wall_of(z, mirror, flip), look["scale"]), 0, 1).astype(np.float32)
        elif v is None:
            p = source()
            p.upright = bool(place) or bool(cls.along and turn % 180)
            p.gap, p.offset, p.across = gap, look["offset"], across
            p.step(self.pattern_dt if in_beat else dt, look["speed"])
            clock = p.t
            if look["reverse"] and cls.reverses:
                p.t = -clock
            if p.grid:
                v = p.render(rows, cols, look["scale"])
            else:
                f = 4 // MAP_DETAIL if place else 4  # the same maths per light either way
                v = p.render(max(4, rows * f), max(4, cols * f), look["scale"])
                v = cv2.resize(np.ascontiguousarray(v, np.float32), (cols, rows), interpolation=cv2.INTER_AREA)
            p.t = clock
            v = np.clip(np.asarray(v, np.float32).reshape(rows, cols), 0, 1)
            if place:
                self.area_frames[shared] = v
        v = v if cls.wall else v[r, c]
        if is_white_only(z["layout"]):
            grid = np.repeat((255 * (look["low"] + (look["high"] - look["low"]) * v))[..., None], 3, axis=2)
        else:
            colours = dict(look, pal=[hex_to_bgr(c) for c in [look["color"]] + look["colors"]], bg=hex_to_bgr(look["color2"]))
            grid = xi_patterns.colour_lights(v, colours, x, y, unit, cell, self.beat_clock if in_beat else self.colour_clock)
        grid = np.clip(grid + 0.5, 0, 255).astype(np.uint8)
        return (grid.astype(np.float32) * look["level"]).astype(np.uint8) if look["level"] < 1.0 else grid

    def set_look(self, zone_index, look, fade=0.0, start=None):
        """Change one zone's look, fading from the old one over `fade` seconds. `start`: when its timeline began, for a
        zone joining a scene that's already on (nothing = now)."""
        z = self.cfg["zones"][zone_index]
        new = normalize_look(look)
        old = z["look"]
        zid = z["id"]
        if new == old:
            if start is not None:
                self.started[zid] = start
            return
        began = self.started.get(zid, 0.0)
        loops = [[st["loops"] for st in lk.get("steps", ())] for lk in (old, new)]
        if start is None:  # a slider nudged while a timeline plays doesn't send it back to its first step
            start = began if loops[0] and loops[0] == loops[1] else self.timeline_start()
        self.started[zid] = start
        was, now = self.step_now(old, began), self.step_now(new, self.started[zid])  # what the timelines are on
        whole = not any(k in lk for k in ("steps", "picks", "lightLevels") for lk in (old, new))
        self.drop_source(zid, "old")  # from a fade that hadn't finished
        self.fades.pop(zid, None)
        if fade > 0:
            fd = {"from": old, "start": began, "t": 0.0, "dur": float(fade)}
            cur = self.zone_src.get((zid, "cur"))
            if cur and whole and same_content(old, new) and old["mode"] == "media":
                # the same video or picture keeps playing (it can't play twice at once): only its brightness fades
                fd["level_only"] = True
            elif cur:
                # the old look plays on while it fades out. The same pattern or words in other settings carry on from
                # where they are, instead of starting again at every nudge of a slider.
                parts = [("", was)] + [(f"/{k}", p["look"]) for k, p in enumerate(was.get("picks", ()))]
                had = []
                for slot, lk in parts:
                    src = self.zone_src.pop((zid, "cur" + slot), None)
                    if src:
                        self.zone_src[(zid, "old" + slot)] = src
                        had.append((lk, src))
                self.drop_source(zid, "cur")  # single lights a timeline has moved on from
                for slot, lk in [("", now)] + [(f"/{k}", p["look"]) for k, p in enumerate(now.get("picks", ()))]:
                    src = next((q for o, q in had if same_content(o, lk) and lk["mode"] != "media"), None)
                    if src:
                        self.zone_src[(zid, "cur" + slot)] = copy.deepcopy(src)
            self.fades[zid] = fd
        z["look"] = new

    def _sources(self, zid, slot):
        """The keys of a zone's sources in one slot: "cur", and "cur/0", "cur/1"... for its single lights."""
        return [k for k in self.zone_src if k[0] == zid and k[1].split("/")[0] == slot]

    def drop_source(self, zid, slot):
        for key in self._sources(zid, slot):
            src = self.zone_src.pop(key)
            if hasattr(src[1], "close"):
                src[1].close()

    def forget_zone(self, zid):
        """A zone is gone: let go of its files and what was remembered about it."""
        for slot in ("cur", "old"):
            self.drop_source(zid, slot)
        for d in (self.fades, self.relay_state, self.sweep_t, self.started):
            d.pop(zid, None)

    def scene(self, scene_id):
        return next((sc for sc in self.cfg["scenes"] if sc["id"] == scene_id), None)

    def apply_scene(self, scene_id, fade=None, keep=(), beat=None):
        """Play a scene: zones it names take its looks; the rest, and the ones in `keep`, keep theirs. `beat` = Beat
        sync when the scene has none of its own (nothing = as it is)."""
        sc = self.scene(scene_id)
        if not sc:
            return False
        f = sc["fade"] if fade is None else fade
        self.scene_start = self.timeline_start()
        for i, z in enumerate(self.cfg["zones"]):
            if z["id"] in sc["looks"] and z["id"] not in keep:
                self.set_look(i, sc["looks"][z["id"]], f, self.scene_start)
        if sc.get("beat") or beat:
            self.beat = dict(sc.get("beat") or beat)
        self.cfg["current_scene"] = sc["id"]
        return True

    def capture_scene(self, name, fade=2.0, scene_id=None):
        """Save every zone's current look as a scene (replaces scene_id if given)."""
        sc = normalize_scene({"id": scene_id or new_id(), "name": name, "fade": fade,
                              "looks": {z["id"]: z["look"] for z in self.cfg["zones"]}})
        old = self.scene(sc["id"])
        if old:
            sc["renter_ok"] = old["renter_ok"]
            self.cfg["scenes"][self.cfg["scenes"].index(old)] = sc
        else:
            self.cfg["scenes"].append(sc)
        self.cfg["current_scene"] = sc["id"]
        return sc

    def zone_output(self, i, z, dt):
        """The zone's grid after its look, any fade, trim and dimmers."""
        zid = z["id"]
        fd = self.fades.get(zid)
        look = z["look"]
        if fd and fd.get("level_only"):
            fd["t"] += dt
            k = min(1.0, fd["t"] / fd["dur"])
            look = dict(look, level=fd["from"]["level"] + (look["level"] - fd["from"]["level"]) * k)
            if k >= 1.0:
                self.fades.pop(zid, None)
            fd = None
        grid = self.render_zone(z, look, "cur", dt, self.started.get(zid, 0.0))
        if fd:
            fd["t"] += dt
            k = min(1.0, fd["t"] / fd["dur"]) if fd["dur"] > 0 else 1.0
            if k >= 1.0:
                self.fades.pop(zid, None)
                self.drop_source(zid, "old")
            else:
                prev = self.render_zone(z, fd["from"], "old", dt, fd["start"]).astype(np.float32)
                grid = (prev + (grid.astype(np.float32) - prev) * k + 0.5).astype(np.uint8)
        level = z["brightness"] * self.cfg["master_level"] * self.cfg["area_levels"].get(z["area"], 1.0)
        level *= self.beat_factor(z)
        if level < 1.0:
            grid = (grid.astype(np.float32) * level).astype(np.uint8)
        return grid

    def zone_ips(self):
        return sorted({z["ip"] for z in self.cfg["zones"] if z["enabled"] and not zone_problems(z)})

    def poll_ips(self):
        """Every box to ask "are you there?": the ones zones use, then the ones saved in XI Booking."""
        return list(dict.fromkeys(self.zone_ips() + self.extra_ips))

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
            if self.test_mode or self.test_zone is not None:
                self.test_t += dt
            self.pattern_dt = self.motion_dt(dt)
            self.colour_clock += dt
            self.beat_clock += self.pattern_dt
            self.run_autopilot(dt)
            if not self.test_mode and self.source:
                try:
                    follow_in_beat = any(self.in_beat(z) for z in cfg["zones"]
                                         if z["enabled"] and z.get("look", {}).get("mode", "follow") == "follow")
                    frame = (self.source.render(dt, cfg, self.pattern_dt if follow_in_beat else dt)
                             if isinstance(self.source, PatternSource) else self.source.render(dt, cfg))
                    if cfg["grayscale"]:
                        frame = cv2.cvtColor(cv2.cvtColor(frame, cv2.COLOR_BGR2GRAY), cv2.COLOR_GRAY2BGR)
                    self.canvas = frame
                except Exception as e:  # keep the show running
                    self.error = str(e)
        if self.canvas.shape[:2] != (H, W):
            self.canvas = cv2.resize(self.canvas, (W, H))
        self.adjusted = self.look()[self.canvas]  # contrast + brightness

        self.area_frames = {}  # this frame's pattern pictures, shared by an area's lights (render_look)
        buffers = {}  # (ip, port) -> bytearray(512), used length
        self.zone_grids = []
        lut = self.lut()
        for z in cfg["zones"]:
            if not z["enabled"]:
                self.zone_grids.append(None)
                continue
            i = len(self.zone_grids)
            step = 0.0 if self.paused else dt
            remote = self.test_grid_for(z)
            aiming = bool(self.remote_aim and self.remote_aim["zone"] == z["id"] and self.clock() < self.remote_aim["until"])
            if self.test_mode or self.test_zone == i:
                grid, self.test_label = test_grid(z["rows"], z["cols"], self.test_t)
            elif remote is not None:
                grid = remote
            elif aiming:
                grid = np.full((1, z["cols"], 3), 255, np.uint8)  # beams on so people can see where they point
            else:
                grid = self.flashed(z, self.zone_output(i, z, step))
            if self.blackout:
                grid = np.zeros_like(grid)
            self.zone_grids.append(grid)
            if zone_problems(z):
                continue
            if z["channels"]:
                look = self.step_now(z["look"], self.started.get(z["id"], 0.0))
                if look["switch"] in ("on", "off"):
                    self.relay_state[z["id"]] = look["switch"] == "on"
                enc = encode_jobs(grid, z["channels"], lut, self.aims_for(z, look, step), look["haze"] if look["mode"] != "off" else 0,
                                  self.relay_state.get(z["id"], False))
                chk = self.channel_check_for(z)
                if chk:  # every channel of the group at 0 except the one being checked
                    enc = np.zeros_like(enc)
                    enc[0, chk[0], chk[1]] = 255
            else:
                enc = encode_pixels(grid, z["layout"], lut)
            if self.blackout:
                enc = np.zeros_like(enc)  # includes fixed D channels
            for addr, start, data in zone_patch(z, enc):
                key = (z["ip"], addr)
                entry = buffers.setdefault(key, [bytearray(512), 0])
                end = min(512, start + len(data))
                entry[0][start:end] = data[:end - start]
                entry[1] = max(entry[1], end)
        self.wide_src = {k: p for k, p in self.wide_src.items() if k in self.area_frames}
        if self.handed_over:
            # A console runs the lights. One frame from here would be mixed in with its own, so nothing goes out: no
            # look, no dark frame, no blackout. The boxes hold what they had until the console starts.
            self.releasing.clear()
            self.packets_last_frame = 0
            self.nodes.tick(self.poll_ips())
            return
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
        else:
            for key, entry in buffers.items():
                # a universe that got shorter keeps its old length, so the channels nobody uses now go dark
                entry[1] = self.live[key] = max(entry[1], self.live.get(key, 0))
            # A box holds the last frame it was sent. When the last zone on a universe is removed, switched off or
            # moved, send that universe dark a few times, or its lights would stay lit as they were.
            for key in [k for k in self.live if k not in buffers]:
                self.releasing[key] = [self.live.pop(key), RELEASE_FRAMES]
            for key in list(self.releasing):
                used, left = self.releasing[key]
                if key in buffers or left <= 0:
                    del self.releasing[key]
                    continue
                self.net.send(*key, bytes(used))
                self.releasing[key] = [used, left - 1]
        for (ip, addr), (buf, used) in buffers.items():
            self.net.send(ip, addr, bytes(buf[:used]))
        self.net.end_frame()
        self.keep_watch(buffers)
        self.packets_last_frame = len(buffers)
        self.nodes.tick(self.poll_ips())

    def keep_watch(self, buffers):
        """The live channel view: keep a copy of what just went out on the universe someone is looking at."""
        w, t = self.watch, self.mono()
        if not w or t >= w["until"]:
            self.watch_frames.clear()
        elif t >= self._watch_next:
            self._watch_next = max(self._watch_next + 1 / WATCH_FPS, t)
            buf, used = buffers.get((w["ip"], w["port"]), (b"", 0))
            self.watch_frames = (self.watch_frames + [bytes(buf[:used])])[-MAX_WATCH_FRAMES:]

    def preview_canvas(self):
        """Canvas as shown in the source preview (tinted when colour is in use)."""
        if self.cfg["tint"] > 0:
            return colorize(self.adjusted, self.cfg["hue"], self.cfg["tint"])
        return self.adjusted

    def all_dark(self):
        if self.handed_over:
            return
        bo, self.blackout = self.blackout, True
        for _ in range(3):  # UDP: send a few times so one dropped packet can't leave lights on
            self.tick(0)
            time.sleep(0.02)
        self.blackout = bo


# ---------------------------------------------------------------- self-test -
def core_selftest():
    """Checks zone looks, scenes, fades, dimmers and box health. Run by --selftest in CI."""
    import tempfile
    d = tempfile.mkdtemp()
    old = {"zones": [dict(DEFAULT_ZONE, name="Main Array", ip="127.0.0.1", net=0, subnet=3, cols=35, rows=12,
                          layout="L", row_per_universe=True)]}
    for k in ("id", "area", "look"):
        old["zones"][0].pop(k)
    cfg = normalize_config(dict(old, media_folder=d))
    z0 = cfg["zones"][0]
    assert z0["look"]["mode"] == "follow" and len(z0["id"]) == 12, "old configs keep today's behaviour"
    assert normalize_config(cfg)["zones"][0]["id"] == z0["id"], "zone ids are kept"
    eng = Engine(cfg, d)
    eng.nodes.close()
    eng.load(eng.playlist.index(PATTERN_PREFIX + "Plasma"))
    eng.tick(0.05)
    want = sample_zone(eng.adjusted, z0)
    assert np.array_equal(eng.zone_grids[0], want), "follow = the main picture, unchanged"

    def zone(**kw):
        return normalize_zone(dict(DEFAULT_ZONE, ip="127.0.0.1", **kw))
    cfg["zones"] += [zone(name="Bar", area="Bar", cols=6, layout="DRGB", subnet=0),
                     zone(name="Hall", area="Hall", cols=4, layout="RGBW", universe=1),
                     zone(name="White", area="Hall", cols=3, layout="L", universe=2)]
    eng.set_look(1, {"mode": "solid", "color": "#ff0000"})
    eng.set_look(3, {"mode": "solid", "color": "#ff0000", "level": 0.5})
    eng.tick(0.05)
    assert tuple(eng.zone_grids[1][0, 0]) == (0, 0, 255), "solid red (BGR)"
    enc = encode_pixels(eng.zone_grids[1], "DRGB", eng.lut())
    assert list(enc[0, 0]) == [255, 255, 0, 0], list(enc[0, 0])
    assert tuple(eng.zone_grids[3][0, 0]) == (127, 127, 127), "white-only zones ignore colour, keep level"
    eng.set_look(1, {"mode": "off"})
    eng.tick(0.05)
    assert int(eng.zone_grids[1].max()) == 0
    for name in xi_patterns.PATTERNS:  # every pattern draws on small fixtures
        for i in (1, 2, 3):
            eng.set_look(i, {"mode": "pattern", "pattern": name, "color": "#00ff00"})
        for _ in range(3):
            eng.tick(0.05)
        assert eng.zone_grids[1].shape == (1, 6, 3) and eng.zone_grids[1][..., 0].max() == 0, name
    eng.set_look(1, {"mode": "media", "media": "missing.mp4"})
    eng.tick(0.05)
    assert int(eng.zone_grids[1].max()) == 0, "a missing file goes dark, the show keeps running"

    # words and drawings (from Lighting → Live): same format as XI Booking, still ones centred, scrolling ones move
    assert normalize_pixels("19x/0") == "19/00" and normalize_pixels("") == "" and normalize_pixels(5) == ""
    lk = normalize_look({"mode": "draw", "pixels": "9" * 3 + "/" + "0" * 3, "text": "HI\n", "speed": 0})
    assert lk["mode"] == "draw" and lk["text"] == "HI " and lk["pixels"] == "999/000"
    f = drawing_frame("99/99", 4, 6, 0)
    assert f[1, 2] == 1.0 and f[1, 3] == 1.0 and f[1, 1] == 0 and f[0].max() == 0, "still: centred"
    assert drawing_frame("9", 1, 4, 0.0).sum() == 1
    assert drawing_frame("9", 1, 4, 1)[0, 3] == 1.0, "scrolling: comes in from the right"
    assert drawing_frame("9", 1, 4, 4)[0, 0] == 1.0 and drawing_frame("9", 1, 4, 5).sum() == 0, "and leaves on the left"
    eng.set_look(0, {"mode": "draw", "pixels": "/".join(["9" * 35] * 12), "speed": 0})
    eng.tick(0.05)
    assert int(eng.zone_grids[0].min()) == 255, "a full drawing lights every bulb of the array"
    eng.set_look(0, {"mode": "draw", "pixels": "9", "speed": 1})
    eng.tick(0.2)
    eng.tick(0.2)
    assert int(eng.zone_grids[0].max()) == 255 and int(eng.zone_grids[0].sum()) == 255 * 3, "one bulb, scrolling"

    # a still picture fits inside the zone, whole and centred; with speed it pans like before
    pic = os.path.join(d, "logo.png")
    img = np.zeros((10, 40, 3), np.uint8)
    img[:, :20] = 255
    cv2.imwrite(pic, img)
    eng.set_look(0, {"mode": "media", "media": "logo.png", "speed": 0})
    eng.tick(0.05)
    g = eng.zone_grids[0]
    assert g.shape == (12, 35, 3) and int(g[6, 2].max()) == 255 and int(g[6, 33].max()) == 0, "left half lit, right dark"
    assert int(g[0].max()) == 0, "letterboxed top and bottom"
    eng.set_look(0, {"mode": "follow"})

    # scenes and fades
    eng.set_look(1, {"mode": "solid", "color": "#000000"})
    sc = normalize_scene({"name": "Red", "fade": 1.0, "looks": {cfg["zones"][1]["id"]: {"mode": "solid", "color": "#ff0000"}}})
    cfg["scenes"].append(sc)
    assert eng.apply_scene(sc["id"]) and cfg["current_scene"] == sc["id"]
    eng.tick(0.5)
    mid = int(eng.zone_grids[1][0, 0, 2])
    assert 100 < mid < 155, f"half way through a 1 s fade: {mid}"
    eng.tick(0.6)
    assert int(eng.zone_grids[1][0, 0, 2]) == 255 and not eng.fades
    assert cfg["zones"][2]["look"]["mode"] == "pattern", "zones a scene doesn't name keep their look"
    snap = eng.capture_scene("Now")
    assert snap["looks"][cfg["zones"][1]["id"]]["color"] == "#ff0000"

    # changing only a pattern's brightness or colour during a fade keeps it moving from where it was
    eng.set_look(2, {"mode": "pattern", "pattern": "Snake"})
    for _ in range(20):
        eng.tick(0.05)
    eng.set_look(2, {"mode": "pattern", "pattern": "Snake", "color": "#ff0000"}, 0.3)
    assert abs(eng.zone_src[(cfg["zones"][2]["id"], "cur")][1].t - 1.0) < 1e-6
    eng.set_look(2, {"mode": "off"})
    assert not eng.fades and (cfg["zones"][2]["id"], "old") not in eng.zone_src
    # the same picture at another brightness: one source, its brightness fades
    eng.set_look(0, {"mode": "media", "media": "logo.png", "speed": 1})
    eng.tick(0.05)
    src = eng.zone_src[(z0["id"], "cur")][1]
    eng.set_look(0, {"mode": "media", "media": "logo.png", "speed": 1, "level": 0.0}, 1.0)
    eng.tick(0.5)
    assert eng.zone_src[(z0["id"], "cur")][1] is src and 100 < int(eng.zone_grids[0].max()) < 155
    eng.tick(0.6)
    assert int(eng.zone_grids[0].max()) == 0 and not eng.fades
    eng.set_look(0, {"mode": "follow"})

    # a pattern that has run for days moves as smoothly as a new one
    for name in ("Ripples", "Stripes", "Row Wave", "Tunnel"):
        p = xi_patterns.PATTERNS[name]()
        p.step(1.0, 3 * 86400)
        frames = []
        for _ in range(30):
            p.step(1 / 60, 1.0)
            frames.append(np.array(p.render(12, 35, 1.0)))
        assert all(np.abs(a - b).max() > 0 for a, b in zip(frames, frames[1:])), f"{name} stutters after three days"

    # a universe no zone uses any more is sent dark a few times (boxes hold the last frame), then left alone
    sent, real_send = [], eng.net.send
    eng.net.send = lambda ip, addr, data: sent.append((addr, bytes(data)))
    white = cfg["zones"][3]
    eng.set_look(3, {"mode": "solid"})
    eng.tick(0.05)
    assert any(a == 2 and max(data) == 255 for a, data in sent)
    white["enabled"] = False
    sent.clear()
    for _ in range(6):
        eng.tick(0.05)
    dark = [data for a, data in sent if a == 2]
    assert len(dark) == RELEASE_FRAMES and not any(max(data) for data in dark), len(dark)
    white["enabled"] = True
    eng.net.send = real_send

    # settings: a damaged file falls back to the copy of the last good one; a file that isn't ours is refused
    path = os.path.join(d, "cfg.json")
    save_config(cfg, path)
    assert load_config(path)["zones"][0]["id"] == z0["id"]
    with open(path, "w", encoding="utf-8") as f:
        f.write("\x00" * 50)
    assert load_config(path)["zones"][0]["id"] == z0["id"] and os.path.exists(path + ".damaged")
    for text in ("[1]", '{"hello": 1}', '{"zones": 5}', '{"zones": [{"cols": null}]}'):
        with open(path, "w", encoding="utf-8") as f:
            f.write(text)
        try:
            read_config(path)
        except BAD_CONFIG:
            continue
        raise AssertionError(f"accepted {text}")

    # dimmers and the per-zone test
    cfg["master_level"] = 0.5
    cfg["area_levels"]["Bar"] = 0.5
    eng.tick(0.05)
    assert int(eng.zone_grids[1][0, 0, 2]) == 63, int(eng.zone_grids[1][0, 0, 2])
    cfg["master_level"], cfg["area_levels"] = 1.0, {}
    eng.test_zone = 1
    eng.tick(0.05)
    assert int(eng.zone_grids[1][0, 0, 2]) == 255 and eng.test_label
    eng.test_zone = None
    eng.blackout = True
    eng.tick(0.05)
    assert all(g is None or int(g.max()) == 0 for g in eng.zone_grids)
    eng.blackout = False

    # light groups from XI Booking: channels driven by their job
    par = zone(name="Pars", area="VIP", cols=2, channels=[{"job": "dimmer"}, {"job": "red"}, {"job": "green"},
                                                           {"job": "blue"}, {"job": "shutter", "value": 12}], universe=3)
    assert par["layout"] == "LRGB0" and par["rows"] == 1 and not is_white_only(par["layout"])
    head = zone(name="Heads", area="VIP", cols=2, universe=4, source="booking",
                channels=[{"job": "pan"}, {"job": "panFine"}, {"job": "tilt"}, {"job": "dimmer"}, {"job": "fixed", "value": 7}],
                spots={"Parked": [[0.5, 0.0]], "Ball": [[0.25, 0.5], [0.75, 0.5]], "Floor": [[0.5, 1.0]]})
    haze = zone(name="Hazer", area="VIP", cols=1, universe=5, channels=[{"job": "haze"}, {"job": "fan"}])
    relay = zone(name="Fans", area="Mezz", cols=1, universe=6, channels=[{"job": "relay"}])
    cfg["zones"] += [par, head, haze, relay]
    ip_, ih, iz, ir = (len(cfg["zones"]) - k for k in (4, 3, 2, 1))
    eng.set_look(ip_, {"mode": "solid", "color": "#ff0000"})
    eng.set_look(ih, {"mode": "solid", "color": "#ffffff", "aim": "Ball"})
    eng.set_look(iz, {"mode": "solid", "haze": 2})
    eng.set_look(ir, {"mode": "off", "switch": "on"})
    eng.tick(0.05)
    enc = encode_jobs(eng.zone_grids[ip_], par["channels"], eng.lut(), None, 0, False)
    assert list(enc[0, 0]) == [255, 255, 0, 0, 12], list(enc[0, 0])
    aims = eng.aims_for(head, head["look"], 0)
    assert aims == [(0.25, 0.5), (0.75, 0.5)], aims
    enc = encode_jobs(eng.zone_grids[ih], head["channels"], eng.lut(), aims, 0, False)
    assert list(enc[0, 0]) == [64, 0, 128, 255, 7] and list(enc[0, 1]) == [191, 255, 128, 255, 7], enc.tolist()
    eng.set_look(ih, {"mode": "solid", "aim": "Ball|Floor", "sweep": 1})
    a0 = eng.aims_for(head, head["look"], 10.0)
    assert abs(a0[0][1] - 0.75) < 1e-6, a0  # half way from Ball (0.5) to Floor (1.0)
    eng.set_look(ih, {"mode": "solid", "aim": ""})
    assert eng.aims_for(head, head["look"], 0) == [(0.5, 0.0), (0.5, 0.0)], "no spot = Parked"
    assert list(encode_jobs(eng.zone_grids[iz], haze["channels"], eng.lut(), None, 2, False)[0, 0]) == [160, 160]
    assert list(encode_jobs(eng.zone_grids[ir], relay["channels"], eng.lut(), None, 0, True)[0, 0]) == [255]
    # a layout (Dec 28): two upright 8-section bars, one above the other, and a one-pixel light beside them
    e4 = Engine(dict(cfg, zones=[]))
    rgb = [{"job": j, "pixel": p} for p in range(1, 9) for j in ("red", "green", "blue")]
    bars_xy = [[0.0, (s + 9 * b) / 16] for b in range(2) for s in range(8)]
    e4.cfg["zones"] = [
        normalize_zone(dict(DEFAULT_ZONE, ip="127.0.0.1", id="bars", area="Stage", cols=16, channels=rgb,
                            map={"rows": 17, "cols": 9, "xy": bars_xy})),
        normalize_zone(dict(DEFAULT_ZONE, ip="127.0.0.1", id="side", area="Stage", cols=1, start_channel=101,
                            channels=[{"job": "red"}, {"job": "green"}, {"job": "blue"}],
                            map={"rows": 17, "cols": 9, "xy": [[1.0, 0.5]]}))]
    assert e4.cfg["zones"][0]["map"]["rows"] == 17
    assert normalize_map({"rows": 2, "cols": 2, "xy": [[0, 0]]}, 16) is None, "a map for other lights is ignored"
    for name in xi_patterns.PATTERNS:
        for i in (0, 1):
            e4.set_look(i, {"mode": "pattern", "pattern": name, "color": "#ff0000"})
        for _ in range(4):
            e4.tick(0.05)
        assert e4.zone_grids[0].shape == (1, 16, 3) and e4.zone_grids[1].shape == (1, 1, 3), name
        assert len(e4.area_frames) == 1, f"{name}: one picture for the whole area"
    for i in (0, 1):
        e4.set_look(i, {"mode": "pattern", "pattern": "Bounce", "color": "#ff0000"})
    tops = []
    for _ in range(132):  # the glow runs down through both bars, in order
        e4.tick(1 / 60)
        tops.append(int(e4.zone_grids[0][0, :, 2].argmax()))
    assert tops == sorted(tops) and set(range(1, 14)) <= set(tops), tops
    # Equalizer stands up on a wall: whatever is lit is lit from the bottom
    e4.set_look(0, {"mode": "pattern", "pattern": "Equalizer", "color": "#ff0000"})
    for _ in range(60):
        e4.tick(0.05)
        col = e4.zone_grids[0][0, :, 2].astype(int)
        assert (np.diff(col) >= 0).all(), col
    # bars (Dec 28): "along" patterns run down each bar, one row per bar, and the colours know which bar a light is on
    plain = normalize_map({"rows": 2, "cols": 2, "xy": [[0, 0]] * 16}, 16)
    assert plain.get("len", 1) == 1, "an older XI Booking sends no bars"
    e4.cfg["zones"][0] = normalize_zone(dict(e4.cfg["zones"][0], map={
        "rows": 17, "cols": 9, "xy": bars_xy, "bars": 2, "len": 8,
        "at": [[b, 7 - s] for b in range(2) for s in range(8)], "gap": [4, 1]}))
    del e4.cfg["zones"][1]
    e4.set_look(0, {"mode": "pattern", "pattern": "Bar Fill", "color": "#ff0000", "colors": ["#0000ff"], "colorBy": "bars"})
    lit = 0
    for _ in range(80):
        e4.tick(0.05)
        g = e4.zone_grids[0][0].astype(int)
        assert g[:8, 0].max() == 0 and g[8:, 2].max() == 0, "bar 1 red, bar 2 blue"
        assert (np.diff(g[:8, 2]) <= 1).all(), "fills from the bottom (section 1 here)"
        lit = max(lit, g[:8, 2].min())
    assert lit > 200, "and fills up"
    look = normalize_look({"mode": "pattern", "pattern": "Gradient", "colors": ["#00ff00", "blue"] + ["#0000ff"] * 5,
                           "amounts": [2, 9, "x"], "colorBy": "time", "colorEvery": 0})
    assert len(look["colors"]) == 4 and look["amounts"][:2] == [2, 5] and len(look["amounts"]) == 5 and look["colorEvery"] == 4, look
    assert normalize_look(look) == look and normalize_look({"colorBy": "sideways", "colorEvery": 0.01})["colorBy"] == "brightness"
    v, spots = np.ones((1, 4)), (np.array([[0, .3, .6, 1]]), np.zeros((1, 4)), np.array([[0, 1, 2, 3]]), np.array([[0, 1, 2, 3]]))
    two = {"pal": [(0, 0, 255), (255, 0, 0)], "bg": (0, 0, 0), "amounts": [1, 1], "colorEvery": 2.0, "colorBlend": "hard"}
    paint = lambda by, t: [int(c[2] > 0) for c in xi_patterns.colour_lights(v, dict(two, colorBy=by), *spots, t)[0]]
    assert paint("time", 1.9) == [1, 1, 1, 1] and paint("time", 2.1) == [0, 0, 0, 0], "all change together"
    assert paint("bars", 0) == [1, 0, 1, 0] and paint("bars", 2.1) == [0, 1, 0, 1], "bars swap"
    assert paint("across", 0)[:3] == [1, 1, 0], "left half, right half"
    # every pattern also plays as the main picture
    for name in xi_patterns.PATTERNS:
        shot = PatternSource(name).render(0.1, normalize_config({}))
        assert shot.shape == (120, 350, 3) and shot.dtype == np.uint8, name
    # a brightness range: the colour holds, and a background that isn't black keeps its own colour
    one = {"pal": [(0, 0, 200)], "bg": (0, 0, 0), "amounts": [1], "colorBy": "brightness", "colorEvery": 0, "colorBlend": "soft", "low": 0.5, "high": 0.8}
    lit = lambda **more: xi_patterns.colour_lights(np.array([[0.0, 0.5, 1.0]]), dict(one, **more), spots[0][:, :3], spots[1][:, :3], spots[2][:, :3], spots[3][:, :3], 0)[0].round(3).tolist()
    assert lit() == [[0, 0, 100], [0, 0, 130], [0, 0, 160]], lit()
    assert lit(bg=(50, 0, 0), low=0.4)[0] == [102, 0, 0] and lit(low=0.0, high=1.0) == [[0, 0, 0], [0, 0, 100], [0, 0, 200]]
    assert lit(pal=[(0, 0, 200), (200, 0, 0)], amounts=[1, 1], low=1.0, high=1.0) == [[200, 0, 0], [200, 0, 0], [0, 0, 200]], "only the colour moves"
    look = normalize_look({"low": 0.9, "high": 0.6})
    assert (look["low"], look["high"]) == (0.6, 0.6) and normalize_look({"low": "x"})["low"] == 0.0
    # turned pictures cover the turned area; mirrored, the bottom bar shows what the top one does
    u, _, rr, cc = turn_places(np.array([0.0, 1.0]), np.array([0.5, 0.5]), 12, 35, 90)
    assert (rr, cc) == (35, 12) and np.allclose(u, 0.5), (rr, cc, u)
    u, vv, _, _ = turn_places(np.array([0.0]), np.array([0.0]), 12, 35, 180)
    assert (u[0], vv[0]) == (1, 1)
    e4.set_look(0, {"mode": "pattern", "pattern": "Row Cascade (random)", "color": "#ff0000", "mirror": "ends"})
    for _ in range(10):
        e4.tick(0.05)
        g = e4.zone_grids[0][0, :, 2]
        assert (g[8:] == g[:8][::-1]).all(), "the bottom bar copies the top one"
    for name in xi_patterns.PATTERNS:
        for turn in (0, 45, 90, 180):
            e4.set_look(0, {"mode": "pattern", "pattern": name, "turn": turn, "reverse": True, "offset": 0, "mirror": "both"})
            e4.tick(0.05)
            assert e4.zone_grids[0].shape == (1, 16, 3), name
    # turned a quarter on bars, a pattern goes from bar to bar: every light of a bar is the same (Dec 28)
    for name, p in xi_patterns.PATTERNS.items():
        if p.along and p.turns:
            for turn in (90, 225, 270):
                e4.set_look(0, {"mode": "pattern", "pattern": name, "color": "#ffffff", "turn": turn})
                for _ in range(4):
                    e4.tick(0.05)
                    g = e4.zone_grids[0][0].astype(int)
                    assert np.ptp(g[:8], axis=0).max() == 0 and np.ptp(g[8:], axis=0).max() == 0, (name, turn)
    # patterns made for the wall: whole bars are one light in the ones that light bars, a bar is never split
    for name in ("Center Out", "Carousel", "Call and Answer", "Pillars", "Stabs"):
        e4.set_look(0, {"mode": "pattern", "pattern": name, "color": "#ffffff"})
        for _ in range(8):
            e4.tick(0.05)
            g = e4.zone_grids[0][0].astype(int)
            assert np.ptp(g[:8], axis=0).max() == 0 and np.ptp(g[8:], axis=0).max() == 0, name
    look = normalize_look({"turn": -90, "mirror": "x", "reverse": 1, "offset": 9})
    assert (look["turn"], look["mirror"], look["reverse"], look["offset"]) == (270, "none", False, 2.0)
    e4.set_look(0, {"mode": "pattern", "pattern": "Bounce", "color": "#ff0000"})
    # a follow look takes the main picture where each pixel hangs
    e4.set_look(0, {"mode": "follow"})
    e4.canvas = np.zeros((e4.cfg["canvas_h"], e4.cfg["canvas_w"], 3), np.uint8)
    e4.canvas[: e4.cfg["canvas_h"] // 2] = 255
    e4.paused = True
    e4.tick(0.05)
    col = e4.zone_grids[0][0, :, 2]
    assert col[:7].min() == 255 and col[9:].max() == 0, col

    # lights with sections (Dec 17): 2 pixel bars of 8 RGBA sections + whole-bar strobe and dimmer (Mega Bar 34ch)
    bar_ch = ([{"job": j, "pixel": p} for p in range(1, 9) for j in ("red", "green", "blue", "amber")]
              + [{"job": "shutter", "value": 0}, {"job": "dimmer"}])
    bar = normalize_zone(dict(DEFAULT_ZONE, ip="127.0.0.1", channels=bar_ch, cols=2 * channel_sections(normalize_channels(bar_ch))))
    assert channel_sections(bar["channels"]) == 8 and zone_lights(bar) == 2 and bar["cols"] == 16 and not zone_problems(bar)
    assert zone_universes(bar) == [port_address(0, 0, 0)]
    g = np.zeros((1, 16, 3), np.uint8)
    for px in range(16):
        g[0, px] = (0, 0, 16 * px + 10)  # each section its own red
    lin = build_lut(1.0)
    e = encode_jobs(g, bar["channels"], lin, None, 0, False)
    assert e.shape == (1, 2, 34), e.shape
    assert [int(e[0, 0, 4 * k]) for k in range(8)] == [16 * k + 10 for k in range(8)], "bar 1: section k red = its own pixel"
    assert [int(e[0, 1, 4 * k]) for k in range(8)] == [16 * (8 + k) + 10 for k in range(8)], "bar 2 starts at pixel 9"
    assert int(e[0, 0, 33]) == 255 and int(e[0, 0, 32]) == 0, "dimmer held full under colour, shutter at its value"
    eng.remote_test = {"zone": bar["id"], "id": "t", "start": 0.0, "until": 99.0}
    clock, eng.clock = eng.clock, (lambda: 0.1)
    tg = eng.test_grid_for(bar)
    eng.clock, eng.remote_test = clock, None
    assert tg.shape == (1, 16, 3) and tg[0, :8].min() == 255 and tg[0, 8:].max() == 0, "Test lights all of light 1's sections"
    too_big = normalize_zone(dict(DEFAULT_ZONE, ip="127.0.0.1", start_channel=480, channels=bar_ch, cols=16))
    assert zone_problems(too_big), "2 x 34 channels from 480 runs past 512"
    # Find and check (Dec 17): blink light 3 of 4 (counting left to right, as XI Booking lists them), then one channel
    fz = normalize_zone(dict(DEFAULT_ZONE, ip="127.0.0.1", channels=[{"job": "dimmer"}, {"job": "red"}, {"job": "green"}, {"job": "blue"}], cols=4))
    clock = eng.clock
    for t, lit in ((0.1, True), (0.4, False)):
        eng.clock = lambda t=t: 1000.0 + t
        eng.remote_test = {"zone": fz["id"], "id": "f", "start": 1000.0, "until": 1100.0, "light": 2, "channel": None}
        fg = eng.test_grid_for(fz)
        assert (fg[0, 2].min() == 255) == lit and fg[0, [0, 1, 3]].max() == 0, "only light 3 blinks"
    eng.clock = lambda: 1000.1
    for flip, slot in ((False, 2), (True, 1)):  # a reversed chain: the light third from the left has the second address
        fz2 = dict(fz, flip_x=flip)
        enc = encode_jobs(eng.test_grid_for(fz2), fz2["channels"], eng.lut(), None, 0, False)
        out = list(zone_patch(fz2, enc))[0][2]
        assert [i for i in range(4) if out[i * 4 + 1] == 255] == [slot], (flip, list(out))
    eng.remote_test = {"zone": fz["id"], "id": "c", "start": 1000.0, "until": 1100.0, "light": 1, "channel": 3}
    assert eng.channel_check_for(fz) == (1, 3)
    eng.remote_test["channel"] = 9
    assert eng.channel_check_for(fz) is None, "a channel the light doesn't have is ignored"
    eng.clock, eng.remote_test = clock, None
    assert eng.relay_state[relay["id"]] is True
    eng.set_look(ir, {"mode": "off", "switch": "keep"})
    eng.tick(0.05)
    assert eng.relay_state[relay["id"]] is True, "keep holds the last on/off"
    # Test from XI Booking: light 1, then light 2, then all
    clock = [1000.0]
    eng.clock = lambda: clock[0]
    eng.remote_test = {"zone": par["id"], "id": "t", "start": 1000.0, "until": 1010.0}
    eng.tick(0.05)
    assert [int(v.max()) for v in eng.zone_grids[ip_][0]] == [255, 0]
    clock[0] = 1000.7
    eng.tick(0.05)
    assert [int(v.max()) for v in eng.zone_grids[ip_][0]] == [0, 255]
    clock[0] = 1002.0
    eng.tick(0.05)
    assert int(eng.zone_grids[ip_].min()) == 255
    clock[0] = 1011.0
    eng.tick(0.05)
    assert tuple(eng.zone_grids[ip_][0, 0]) == (0, 0, 255), "test over: back to the look"
    # the aim pad: heads lit white and pointing where the finger is
    eng.remote_aim = {"zone": head["id"], "light": 1, "pan": 1.0, "tilt": 0.0, "until": 1020.0}
    eng.tick(0.05)
    assert int(eng.zone_grids[ih].min()) == 255 and eng.aims_for(head, head["look"], 0)[1] == (1.0, 0.0)
    eng.remote_aim = None
    # beat sync: clamps brightness between low and high, only in its areas
    t0 = [500.0]
    eng.beat_tracker = xi_beat.BeatTracker(clock=lambda: t0[0])
    eng.beat = xi_beat.normalize_beat({"on": True, "low": 30, "high": 80, "areas": ["VIP"]})
    eng.set_look(ip_, {"mode": "solid", "color": "#ffffff"})
    eng.tick(0.05)
    assert int(eng.zone_grids[ip_][0, 0, 0]) == 204, "no beat yet: steady at Highest (80%)"
    eng.beat_tracker.feed(xi_beat.beat_packet(device=1, bpm=120))
    eng.tick(0.05)
    assert int(eng.zone_grids[ip_][0, 0, 0]) == 204, "on the beat: Highest"
    t0[0] += 0.4
    eng.tick(0.05)
    assert int(eng.zone_grids[ip_][0, 0, 0]) == 76, "after the fade: Lowest (30%)"
    assert eng.beat_factor(relay) == 1.0, "areas not in beat sync don't pulse"
    eng.beat = dict(xi_beat.DEFAULT_BEAT)
    sc = normalize_scene({"name": "Club", "looks": {}, "beat": {"on": True, "low": 40}})
    cfg["scenes"].append(sc)
    eng.apply_scene(sc["id"])
    assert eng.beat["on"] and eng.beat["low"] == 40, "a scene can turn beat sync on"
    assert normalize_scene({"name": "x"})["beat"] is None
    # beat motion: patterns follow the CDJs' beat clock (normal speed at 120 BPM, a push on each beat)
    bt = [900.0]
    eng.beat_tracker = xi_beat.BeatTracker(clock=lambda: bt[0])
    eng._beat_pos = None
    eng.beat = xi_beat.normalize_beat({"on": False})
    eng.beat_tracker.feed(xi_beat.beat_packet(device=1, bpm=120))
    bt[0] += 0.1
    eng.motion_dt(0.05)
    bt[0] += 0.1
    assert eng.motion_dt(0.05) == 0.05, "Beat sync off in XI Booking: patterns move as before, even with the CDJs playing"
    eng.beat = xi_beat.normalize_beat({"on": True, "areas": ["VIP"]})
    assert eng.in_beat({"area": "VIP"}) and not eng.in_beat({"area": "Bar"}), "motion only in Beat sync's areas"
    eng.beat_tracker = xi_beat.BeatTracker(clock=lambda: bt[0])
    eng._beat_pos = None
    assert eng.motion_dt(0.05) == 0.05, "no CDJs playing: patterns move as before"

    def one_beat(bpm, steps=10):
        eng.beat_tracker.feed(xi_beat.beat_packet(device=1, bpm=bpm))
        moved = []
        for _ in range(steps):
            bt[0] += 60.0 / bpm / steps
            moved.append(eng.motion_dt(60.0 / bpm / steps))
        return moved
    one_beat(120)  # first beat starts the clock
    m = one_beat(120)
    assert abs(sum(m) - 0.5) < 0.02, f"120 BPM: one beat moves like half a second ({sum(m):.3f})"
    assert sum(m[:5]) > 2 * sum(m[5:]), "motion surges right after the beat"
    m = one_beat(240)
    assert abs(sum(m) - 0.5) < 0.02 and abs(sum(m) / 0.25 - 2) < 0.1, "twice the tempo, twice the speed"
    cfg["beat_motion"] = False
    assert eng.motion_dt(0.05) == 0.05, "Beat motion off: patterns move as before"
    cfg["beat_motion"] = True
    eng.beat = dict(xi_beat.DEFAULT_BEAT)
    eng.beat_tracker = xi_beat.BeatTracker(clock=lambda: t0[0])
    assert normalize_config({"beat_motion": False})["beat_motion"] is False and normalize_config({})["beat_motion"] is True
    del cfg["zones"][-4:]
    eng.clock = time.time

    # box health
    w = NodeWatcher(port=0)
    assert w.ok
    reply = (b"Art-Net\x00" + struct.pack("<H", 0x2100) + bytes([127, 0, 0, 1]) + bytes(12) +
             b"BAR BOX".ljust(18, b"\x00") + bytes(200))
    assert parse_artpoll_reply(reply) == ("127.0.0.1", "BAR BOX")
    w.tick(["127.0.0.1"], now=100.0)
    assert w.status("127.0.0.1", now=100.0) == "unknown"
    assert w.status("127.0.0.1", now=120.0) == "not answering"
    tx = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    tx.sendto(reply, ("127.0.0.1", w.sock.getsockname()[1]))
    tx.close()
    time.sleep(0.05)
    w.tick(["127.0.0.1"], now=121.0)
    assert w.status("127.0.0.1", now=121.0) == "answering"
    assert w.status("127.0.0.1", now=150.0) == "not answering"
    # a box saying it is merging two sources (Resolume or a second copy of this app) is reported
    rep = bytearray(reply.ljust(239, b"\x00"))
    rep[18], rep[19], rep[173] = 0, 3, 4
    rep[174:178] = bytes([0x80] * 4)
    rep[182:186] = bytes([0x80, 0x88, 0x80, 0x88])  # outputs 2 and 4 merging
    rep[190:194] = bytes([0, 1, 2, 3])
    assert parse_artpoll_merging(bytes(rep)) == [0x31, 0x33], parse_artpoll_merging(bytes(rep))
    tx = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    tx.sendto(bytes(rep), ("127.0.0.1", w.sock.getsockname()[1]))
    tx.close()
    time.sleep(0.05)
    w.tick(["127.0.0.1"], now=200.0)
    assert w.merging(now=200.0) == {"127.0.0.1": [0x31, 0x33]} and w.merging(now=260.0) == {}
    rep_box = w.box_report("127.0.0.1", now=200.0)
    assert rep_box["outputs"] == ["0:3:0", "0:3:1", "0:3:2", "0:3:3"] and rep_box["merging"] == ["0:3:1", "0:3:3"], rep_box
    assert w.box_report("127.0.0.1", now=260.0)["outputs"] == []

    # Find boxes: a box nobody told this app about, its outputs over two replies, RDM, and its own address left out
    def scan(replies, addrs, **k):
        w.start_scan("s1", [], addresses=lambda: addrs)
        for _ in range(200):
            if w.scan["addrs"] is not None:
                break
            time.sleep(0.01)
        assert w.scan_tick(now=300.0) is None
        for r in replies:
            w._scan_heard(bytes(r), "2.0.0.50")
        assert w.scan_tick(now=304.0) is None and w.scan["asked"] == 2
        res = w.scan_tick(now=305.1)
        assert w.scan is None and w.scan_tick(now=306.0) is None, "a finished scan reports once"
        return res

    box = bytearray(rep)
    box[10:14] = bytes([2, 0, 0, 108])
    box[23] = 0x02
    box[44:54] = b"STAGE NODE"
    box[201:207] = bytes([1, 2, 3, 4, 5, 6])
    more = bytearray(box)
    more[190:194] = bytes([4, 5, 6, 7])
    own = bytearray(box)
    own[10:14] = bytes([2, 0, 0, 10])
    other_app = bytearray(box)          # Resolume and friends answer polls too: a controller with no outputs
    other_app[10:14] = bytes([2, 0, 0, 77])
    other_app[174:178], other_app[200] = bytes(4), 1
    r = scan([box, more, own, other_app, b"junk"], ["2.0.0.10"])
    assert [b["ip"] for b in r["boxes"]] == ["2.0.0.108"] and r["onNetwork"] is True and r["id"] == "s1", r
    b = r["boxes"][0]
    assert b["outputs"] == [f"0:3:{i}" for i in range(8)] and b["rdm"] and not b["shared"] and b["longName"] == "STAGE NODE", b
    twin = bytearray(box)
    twin[23], twin[206] = 0, 9          # a second box on the same address
    assert scan([box, twin], ["2.0.0.10"])["boxes"][0]["shared"]
    r = scan([], ["192.168.1.20"])
    assert r["boxes"] == [] and r["onNetwork"] is False, r
    assert scan([], [])["onNetwork"] is None
    assert rep_box["from"] == address_to("127.0.0.1") == "127.0.0.1" and address_to("not an ip") == ""
    w.close()
    xi_beat.beat_selftest()
    print("core selftest ok")


def show_selftest():
    """Timelines, single lights and venue-wide patterns (Dec 28)."""
    import tempfile
    red, blue = {"mode": "solid", "color": "#ff0000"}, {"mode": "solid", "color": "#0000ff"}
    chase = {"mode": "pattern", "pattern": "Plasma", "color": "#00ff00"}
    # checking what comes in
    assert normalize_look(red) == dict(DEFAULT_LOOK, amounts=[1], **red), "an ordinary look has no new fields"
    lk = normalize_look({"steps": [{"look": dict(red, picks=[{"lights": [2, 2, -1, "x", True, 500], "look": blue}, {"lights": [2], "look": red}],
                                                 lightLevels={"1": 0.5, "0": 1, "x": 0.2, "3": "bad"}), "loops": 2.4},
                                   "junk", {"look": dict(chase, wide=True), "loops": 999}], "cycle": 3})
    assert lk["color"] == "#ff0000" and [st["loops"] for st in lk["steps"]] == [2, MAX_LOOPS] and lk["cycle"] == 2 + MAX_LOOPS
    assert [p["lights"] for p in lk["picks"]] == [[2]] and lk["lightLevels"] == {"1": 0.5} and lk["steps"][1]["look"]["wide"] is True
    assert normalize_look(lk) == lk and one_look(lk)["color"] == "#ff0000" and "steps" not in one_look(lk)
    assert "wide" not in normalize_look(dict(red, wide=True)) and "steps" not in normalize_look({"steps": []})
    assert is_strobe(normalize_look({"steps": [{"look": {"mode": "pattern", "pattern": "Static"}}]}))
    # where a timeline is: 2 loops, then 1, in a scene of 4
    assert [step_index([2, 1], t, 4) for t in (0, 1.9, 2, 2.9, 3, 3.9, 4, 6)] == [0, 0, 1, 1, 0, 0, 0, 1]
    assert autopilot_step(1, 64.5, 4, 3) == (0, 0.5) and autopilot_step(1, 10, 4, 3) == (1, 10)

    def zone(zid, **kw):
        return dict(DEFAULT_ZONE, ip="127.0.0.1", id=zid, layout="RGB", **kw)
    rgb = [{"job": j, "pixel": p} for p in (1, 2) for j in ("red", "green", "blue")]
    cfg = normalize_config({"media_folder": tempfile.mkdtemp(), "zones": [
        zone("grid", rows=4, cols=6), zone("row", cols=3, universe=1), zone("bars", cols=4, universe=2, channels=rgb)]})
    grid, row, bars = cfg["zones"]
    assert [light_units(z) for z in (grid, row, bars)] == [(0, 0), (3, 1), (2, 2)]
    eng = Engine(cfg, cfg["media_folder"])
    eng.nodes.close()
    places = [[(i % 6) / 5, (i // 6) / 8] for i in range(24)] + [[x, 0.75] for x in (0, 0.5, 1)] + [[x, 1] for x in (0, 0.2, 0.8, 1)]
    venue = {"rows": 9, "cols": 12, "bars": 31, "len": 1, "gap": [2.2, 2], "zones": {}}
    for z, a, b in ((grid, 0, 24), (row, 24, 27), (bars, 27, 31)):
        venue["zones"][z["id"]] = {"xy": places[a:b], "at": [[i, 0] for i in range(a, b)]}
    eng.venue = venue_maps(venue, cfg["zones"])
    assert set(eng.venue) == {"grid", "row", "bars"}
    # one light on its own, and one turned down
    eng.set_look(2, dict(red, picks=[{"lights": [1, 9], "look": blue}], lightLevels={"0": 0.5}))
    eng.set_look(0, dict(red, picks=[{"lights": [0], "look": blue}]))
    eng.tick(0.05)
    assert eng.zone_grids[2][0].tolist() == [[0, 0, 127]] * 2 + [[255, 0, 0]] * 2, eng.zone_grids[2]
    assert (eng.zone_grids[0] == [0, 0, 255]).all(), "a grid goes as a whole"
    # a wide pattern: the array, the row and the bars show parts of one picture
    wide = dict(chase, pattern="Wipe", wide=True, mirror="sides")
    for i in range(3):
        eng.set_look(i, wide)
    for _ in range(9):
        eng.tick(0.1)
    assert len(eng.wide_src) == 1 and eng.zone_grids[0].shape == (4, 6, 3)
    g = eng.zone_grids[0][..., 1].astype(int)
    assert abs(g - g[:, ::-1]).max() <= 1, "mirrored across the venue"
    at = next(iter(eng.wide_src.values())).t
    eng.set_look(0, red, 0.3)
    eng.set_look(1, dict(wide, speed=2), 0.3)
    eng.tick(0.1)
    assert {round(p.t - at, 3) for p in eng.wide_src.values()} == {0.1, 0.3}, "carries on when an area leaves or changes speed"
    for _ in range(4):
        eng.tick(0.1)
    # a slider nudged on a running timeline doesn't send it back to the start; its patterns carry on too
    steps = [{"look": red, "loops": 1}, {"look": chase, "loops": 1}]
    eng.set_look(1, {"steps": steps})
    for _ in range(45):
        eng.tick(0.1)
    src = eng.zone_src[("row", "cur")][1]
    assert eng.zone_grids[1][..., 2].max() == 0 and 0.3 < src.t < 0.7
    eng.set_look(1, {"steps": [dict(st, look=dict(st["look"], level=0.5)) for st in steps]}, 0.3)
    eng.tick(0.1)
    assert eng.zone_src[("row", "cur")][1].t > src.t - 0.01 and ("row", "old") in eng.zone_src
    for _ in range(36):
        eng.tick(0.1)
    assert eng.zone_grids[1][0, 0].tolist() == [0, 0, 127], "and round again"
    eng.net.sock.close()
    print("show engine selftest ok")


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
