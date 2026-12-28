"""
Built-in grayscale patterns for XI Pattern Master.

Each pattern renders a float image in 0..1 at canvas size. "Grid" patterns are
drawn per bulb (at the main zone's rows x cols) and scaled up, so every light
gets a crisp value; "smooth" patterns are drawn at canvas resolution.

Controls shared by all patterns: speed (time multiplier) and scale (size of features).
"""
import math

import cv2
import numpy as np

TAU = 2 * math.pi


def smoothstep(e0, e1, x):
    t = np.clip((x - e0) / (e1 - e0), 0, 1)
    return t * t * (3 - 2 * t)


def from_both_ends(render_up, H, W):
    """Turn an upward pattern so it rises along the long side from both ends at once.

    The main array is 12 rows of 35 on the ceiling, with the 35 running bar to stage,
    so "up" for Fire and Equalizer should run along the 35, starting at the bar end
    and the stage end together and meeting in the middle. render_up(h, w) draws the
    pattern with its bottom at the last row; each half of the length gets a copy
    turned on its side, the left one mirrored.
    """
    half = (W + 1) // 2
    up = render_up(half, H)             # half x H, bottom = last row
    right = up.T                        # H x half, bottom at the right end
    left = right[:, ::-1]               # bottom at the left end
    return np.ascontiguousarray(np.concatenate([left, right], axis=1)[:, :W])


class Pattern:
    grid = False  # True: render(rows, cols); False: render(H, W)
    upright = False  # True: the lights hang on a wall, so "up" is up (Fire, Equalizer); False: the ceiling array

    def __init__(self):
        # float64 on purpose: with a plain Python float numpy does the maths in 32 bits, and after a pattern has run
        # for a day or more the clock is too big for that: motion freezes for a frame, then jumps two (Dec 26).
        self.t = np.float64(0.0)
        self.rng = np.random.default_rng(11)

    def step(self, dt, speed):
        self.t += dt * speed


# ------------------------------------------------------------- smooth -------
class Noise(Pattern):
    """Flowing smooth noise (two octaves of value noise drifting through time)."""
    def __init__(self):
        super().__init__()
        self.key = None

    def _lattice(self, scale):
        if self.key != scale:
            a = max(2, round(3 * scale))
            self.l1 = self.rng.random((96, a + 1, round(a * 3) + 1), dtype=np.float32)
            self.l2 = self.rng.random((96, 2 * a + 1, round(a * 6) + 1), dtype=np.float32)
            self.key = scale

    @staticmethod
    def _slice(L, u, W, H):
        T = L.shape[0]
        i0 = int(math.floor(u)) % T
        f = u - math.floor(u)
        f = f * f * (3 - 2 * f)
        s = L[i0] * (1 - f) + L[(i0 + 1) % T] * f
        return cv2.resize(s, (W, H), interpolation=cv2.INTER_CUBIC)

    def render(self, H, W, scale):
        self._lattice(scale)
        v = 0.65 * self._slice(self.l1, self.t * 0.6, W, H) + 0.35 * self._slice(self.l2, self.t * 1.1 + 40, W, H)
        return np.clip((v - 0.5) * 2.2 + 0.5, 0, 1)


class Caustics(Pattern):
    """Water caustics: bright wandering web of light."""
    def render(self, H, W, scale):
        aspect = W / H
        x = np.linspace(0, aspect, W, dtype=np.float32)[None, :] * scale * 0.45
        y = np.linspace(0, 1, H, dtype=np.float32)[:, None] * scale * 0.45
        px = np.broadcast_to(np.mod(x * TAU, TAU) - 250, (H, W)).astype(np.float32)
        py = np.broadcast_to(np.mod(y * TAU, TAU) - 250, (H, W)).astype(np.float32)
        ix, iy = px.copy(), py.copy()
        c = np.ones((H, W), np.float32)
        inten = 0.005
        t = self.t * 0.5 + 23.0
        for n in range(5):
            tt = t * (1 - 3.5 / (n + 1))
            nx = px + np.cos(tt - ix) + np.sin(tt + iy)
            ny = py + np.sin(tt - iy) + np.cos(tt + ix)
            ix, iy = nx, ny
            dx = px / (np.sin(ix + tt) / inten)
            dy = py / (np.cos(iy + tt) / inten)
            c += 1.0 / np.sqrt(dx * dx + dy * dy + 1e-6)
        c /= 5
        c = 1.17 - np.power(np.maximum(c, 0), 1.4)
        return np.clip(np.power(np.abs(c), 6) * 1.5, 0, 1)


class Plasma(Pattern):
    def render(self, H, W, scale):
        aspect = W / H
        x = np.linspace(0, aspect, W, dtype=np.float32)[None, :] * 3 / scale
        y = np.linspace(0, 1, H, dtype=np.float32)[:, None] * 3 / scale
        t = self.t
        v = (np.sin(x * 2 + t) + np.sin(y * 3 - t * 1.3) + np.sin((x + y) * 1.5 + t * 0.7)
             + np.sin(np.sqrt((x - aspect) ** 2 + (y - 1.5) ** 2) * 3 - t * 1.6))
        return 0.5 + 0.5 * np.sin(v * math.pi / 2)


class Stripes(Pattern):
    """Soft bars sliding sideways."""
    angle = 0.0

    def render(self, H, W, scale):
        aspect = W / H
        x = np.linspace(0, aspect, W, dtype=np.float32)[None, :]
        y = np.linspace(0, 1, H, dtype=np.float32)[:, None]
        a = math.radians(self.angle)
        u = x * math.cos(a) + y * math.sin(a)
        v = 0.5 + 0.5 * np.sin(TAU * (u * 1.2 / scale - self.t * 0.4))
        return smoothstep(0.35, 0.65, v)


class DiagonalStripes(Stripes):
    angle = 35.0


class Ripples(Pattern):
    """Rings expanding from the centre."""
    def render(self, H, W, scale):
        aspect = W / H
        x = np.linspace(-aspect / 2, aspect / 2, W, dtype=np.float32)[None, :]
        y = np.linspace(-0.5, 0.5, H, dtype=np.float32)[:, None]
        d = np.sqrt(x * x + y * y)
        v = 0.5 + 0.5 * np.sin(TAU * (d * 2.5 / scale - self.t * 0.6))
        return smoothstep(0.3, 0.7, v)


class Breathe(Pattern):
    def render(self, H, W, scale):
        v = 0.5 - 0.5 * math.cos(self.t * 1.2)
        return np.full((H, W), v * v, np.float32)


# ------------------------------------------------------------- per bulb -----
def comet(d, tail):
    """Brightness of a comet head at d=0 with an exponential tail behind it (d>=0)."""
    return np.where(d >= 0, np.exp(-d / max(0.3, tail)), 0.0) * (d < tail * 4)


class RowCascade(Pattern):
    """Offset stripes: a light runs along every row, each row starting a beat after the last."""
    grid = True

    def render(self, rows, cols, scale):
        c = np.arange(cols, dtype=np.float32)[None, :]
        r = np.arange(rows, dtype=np.float32)[:, None]
        tail = 2.5 * scale
        period = cols + tail * 4
        pos = np.mod(self.t * 14 - r * (period / rows), period)
        return comet(pos - c, tail)


class RowCascadeRandom(Pattern):
    """Like Row Cascade, but each row has its own random timing and speed."""
    grid = True

    def render(self, rows, cols, scale):
        if getattr(self, "_rows", None) != rows:
            self.off = self.rng.random((rows, 1)) * 100
            self.spd = 0.6 + self.rng.random((rows, 1)) * 0.9
            self._rows = rows
        c = np.arange(cols, dtype=np.float32)[None, :]
        tail = 2.5 * scale
        period = cols + tail * 4 + 6
        pos = np.mod(self.t * 14 * self.spd + self.off, period)
        return comet(pos - c, tail)


class RowWave(Pattern):
    """Whole rows fade up and down in sequence, top to bottom."""
    grid = True

    def render(self, rows, cols, scale):
        r = np.arange(rows, dtype=np.float32)[:, None]
        v = 0.5 + 0.5 * np.sin(self.t * 2.5 - r * 0.7 / scale)
        return np.broadcast_to(smoothstep(0.2, 0.9, v), (rows, cols)).copy()


class ColumnRain(Pattern):
    """Drops falling down each column at random times."""
    grid = True

    def render(self, rows, cols, scale):
        if getattr(self, "_cols", None) != cols:
            self.off = self.rng.random((1, cols)) * 100
            self.spd = 0.5 + self.rng.random((1, cols))
            self._cols = cols
        r = np.arange(rows, dtype=np.float32)[:, None]
        tail = 1.8 * scale
        period = rows + tail * 4 + 8
        pos = np.mod(self.t * 7 * self.spd + self.off, period)
        return comet(pos - r, tail)


class Scanner(Pattern):
    """A soft vertical bar sweeping back and forth."""
    grid = True

    def render(self, rows, cols, scale):
        c = np.arange(cols, dtype=np.float32)[None, :]
        ph = (self.t * 0.35) % 2
        pos = (ph if ph < 1 else 2 - ph) * (cols - 1)
        v = np.exp(-((c - pos) / (1.5 * scale)) ** 2)
        return np.broadcast_to(v, (rows, cols)).copy()


class Sparkle(Pattern):
    """Random bulbs flash and fade."""
    grid = True

    def __init__(self):
        super().__init__()
        self.g = None
        self.last_t = 0.0

    def render(self, rows, cols, scale):
        if self.g is None or self.g.shape != (rows, cols):
            self.g = np.zeros((rows, cols), np.float32)
        dt = max(0.0, self.t - self.last_t)
        self.last_t = self.t
        self.g *= math.exp(-dt * 3.0)
        n = self.rng.poisson(rows * cols * dt * 0.35 / scale)
        if n:
            self.g[self.rng.integers(0, rows, n), self.rng.integers(0, cols, n)] = 1.0
        return self.g.copy()


class Static(Pattern):
    """TV-style random static, refreshed ~12x per second at speed 1."""
    grid = True

    def render(self, rows, cols, scale):
        k = int(self.t * 12)
        if getattr(self, "_k", None) != k or getattr(self, "_shape", None) != (rows, cols):
            self.v = self.rng.random((rows, cols)).astype(np.float32) ** 2
            self._k, self._shape = k, (rows, cols)
        return self.v


# ------------------------------------------------------------- Dec 16 -------
def _xy(H, W):
    """Centred coordinates: x across (aspect-correct), y down, both roughly -0.5..0.5 on the short side."""
    aspect = W / max(1, H)
    x = np.linspace(-aspect / 2, aspect / 2, W, dtype=np.float32)[None, :]
    y = np.linspace(-0.5, 0.5, H, dtype=np.float32)[:, None]
    return x, y


class Fire(Pattern):
    """Flames from both ends of a wide zone, meeting in the middle (the array: from the
    bar end and the stage end). A tall zone burns upward; a single row just flickers."""
    def __init__(self):
        super().__init__()
        self.g1 = self.rng.random((24, 48)).astype(np.float32)
        self.g2 = self.rng.random((24, 48)).astype(np.float32)

    def _layer(self, g, H, W, cells_x, cells_y, rise):
        x = np.linspace(0, cells_x, W, dtype=np.float32)[None, :].repeat(H, 0)
        y = (np.linspace(0, cells_y, H, dtype=np.float32)[:, None] + rise).repeat(W, 1)
        return cv2.remap(g, x, np.mod(y, g.shape[0]).astype(np.float32), cv2.INTER_CUBIC, borderMode=cv2.BORDER_WRAP)

    def render(self, H, W, scale):
        if W > H > 8 and not self.upright:  # a wide zone of several rows (the main array)
            return from_both_ends(lambda h, w: self._render_up(h, w, scale), H, W)
        return self._render_up(H, W, scale)

    def _render_up(self, H, W, scale):
        aspect = W / max(1, H)
        cy = 3.0 / scale
        n = (0.65 * self._layer(self.g1, H, W, cy * aspect, cy, self.t * 2.2)
             + 0.35 * self._layer(self.g2, H, W, cy * aspect * 2, cy * 2, self.t * 4.0))
        if H <= 8:  # a single row of lights: just flicker like a fire
            return np.clip(0.25 + 0.9 * (n - 0.3), 0, 1)
        y = np.linspace(0, 1, H, dtype=np.float32)[:, None]  # 0 top, 1 bottom
        return np.clip(n * 1.4 + y * 1.25 - 1.05, 0, 1)


class Aurora(Pattern):
    """Soft curtains of light drifting sideways, rippling slowly."""
    def render(self, H, W, scale):
        x, y = _xy(H, W)
        t = self.t * 0.5
        u = x / scale
        band = (np.sin(u * 3.1 + t) * 0.6 + np.sin(u * 7.3 - t * 1.7) * 0.3 + np.sin(u * 13 + t * 2.3) * 0.15)
        v = np.exp(-((y - 0.15 * np.sin(u * 2 + t * 0.8)) * 3.0) ** 2) * (0.55 + 0.45 * band)
        return np.clip(v * 1.2, 0, 1)


class LavaLamp(Pattern):
    """Blobs that drift, merge and split."""
    def render(self, H, W, scale):
        x, y = _xy(H, W)
        aspect = W / max(1, H)
        f = np.zeros((H, W), np.float32)
        r = 0.16 * scale * (2.2 if H <= 8 else 1.0)  # a single row of lights needs bigger blobs to show
        for i in range(6):
            bx = 0.42 * aspect * math.sin(self.t * (0.21 + 0.07 * i) + i * 1.7)
            by = 0.38 * math.sin(self.t * (0.17 + 0.05 * i) + i * 2.9)
            f += r * r / ((x - bx) ** 2 + (y - by) ** 2 + 1e-3)
        return smoothstep(0.7, 1.4, f)


class Spiral(Pattern):
    """Arms turning around the centre."""
    def render(self, H, W, scale):
        x, y = _xy(H, W)
        a = np.arctan2(y, x)
        d = np.sqrt(x * x + y * y)
        v = 0.5 + 0.5 * np.sin(a * 3 + d * 14 / scale - self.t * 2.0)
        return smoothstep(0.35, 0.75, v)


class Tunnel(Pattern):
    """Rings rushing out of the centre, like flying down a tunnel."""
    def render(self, H, W, scale):
        x, y = _xy(H, W)
        d = np.sqrt(x * x + y * y) + 0.05
        v = 0.5 + 0.5 * np.sin(TAU * (0.35 / (d * scale) + self.t * 0.6))
        return smoothstep(0.4, 0.8, v) * np.clip(d * 3, 0, 1)


class RadarSweep(Pattern):
    """A beam turning around the centre with a fading trail."""
    def render(self, H, W, scale):
        x, y = _xy(H, W)
        a = (np.arctan2(y, x) - self.t * 1.6) % TAU  # 0 at the beam, growing behind it
        return np.exp(-a / (0.9 * scale)).astype(np.float32)


class Checkerboard(Pattern):
    """Squares that swap between light and dark with a soft crossfade."""
    def render(self, H, W, scale):
        x, y = _xy(H, W)
        k = 6 / scale
        cell = (np.floor((x + 10) * k) + np.floor((y + 10) * k)) % 2
        ph = 0.5 + 0.5 * math.sin(self.t * 1.8)
        v = cell * ph + (1 - cell) * (1 - ph)
        return np.broadcast_to(v, (H, W)).astype(np.float32)


class Heartbeat(Pattern):
    """The whole space thumps twice, rests, thumps twice (about 72 beats a minute at speed 1)."""
    def render(self, H, W, scale):
        ph = (self.t * 1.2) % 1.0
        v = math.exp(-((ph - 0.05) / 0.045) ** 2) + 0.7 * math.exp(-((ph - 0.27) / 0.05) ** 2)
        return np.full((H, W), 0.08 + 0.92 * min(1.0, v), np.float32)


class Twinkle(Pattern):
    """Every bulb gently fades up and down on its own slow rhythm, like stars."""
    grid = True

    def render(self, rows, cols, scale):
        if getattr(self, "_shape", None) != (rows, cols):
            self.ph = self.rng.random((rows, cols)) * TAU
            self.fq = 0.4 + self.rng.random((rows, cols)) * 0.9
            self._shape = (rows, cols)
        v = 0.5 + 0.5 * np.sin(self.t * self.fq * 2 + self.ph)
        return (v ** (3 * scale)).astype(np.float32)


def _snake_order(rows, cols):
    """(row, col) of each bulb in back-and-forth order, so a chase runs through the whole grid."""
    r = np.repeat(np.arange(rows), cols)
    c = np.tile(np.arange(cols), rows)
    c = np.where(r % 2 == 1, cols - 1 - c, c)
    return r, c


class TheaterChase(Pattern):
    """Marquee lights: every third bulb on, stepping along."""
    grid = True

    def render(self, rows, cols, scale):
        r, c = _snake_order(rows, cols)
        gap = max(2, int(round(3 * scale)))
        step = int(self.t * 8)
        on = ((np.arange(rows * cols) + step) % gap) == 0
        g = np.zeros((rows, cols), np.float32)
        g[r, c] = on
        return g


class Snake(Pattern):
    """A glowing snake winding back and forth through every bulb."""
    grid = True

    def render(self, rows, cols, scale):
        n = rows * cols
        r, c = _snake_order(rows, cols)
        head = (self.t * 20) % (n + 10)
        d = head - np.arange(n)
        g = np.zeros((rows, cols), np.float32)
        g[r, c] = comet(d, 4 * scale)
        return g


class Wipe(Pattern):
    """Fills across from left to right, then empties the same way."""
    grid = True

    def render(self, rows, cols, scale):
        ph = (self.t * 0.35) % 2
        edge = (ph if ph < 1 else ph - 1) * (cols + 2) - 1
        cc = np.arange(cols, dtype=np.float32)[None, :]
        fill = np.clip(edge - cc + 1, 0, 1)
        v = fill if ph < 1 else 1 - fill
        return np.broadcast_to(v, (rows, cols)).astype(np.float32).copy()


class Bounce(Pattern):
    """A bar of light bouncing from top to bottom and back (side to side on a single row)."""
    grid = True

    def render(self, rows, cols, scale):
        ph = (self.t * 0.45) % 2
        p = ph if ph < 1 else 2 - ph
        if rows == 1:
            c = np.arange(cols, dtype=np.float32)[None, :]
            return np.exp(-((c - p * (cols - 1)) / (1.0 * scale)) ** 2).astype(np.float32)
        r = np.arange(rows, dtype=np.float32)[:, None]
        v = np.exp(-((r - p * (rows - 1)) / (0.9 * scale)) ** 2)
        return np.broadcast_to(v, (rows, cols)).astype(np.float32).copy()


class Equalizer(Pattern):
    """Bars rising and falling like a sound meter. On a wide zone of several rows (the
    array) each row is a bar rising from both ends toward the middle; on one row the
    brightness rises and falls; a tall zone rises from the bottom."""
    grid = True

    def __init__(self):
        super().__init__()
        self.noise = Noise()

    def render(self, rows, cols, scale):
        if cols > rows > 1 and not self.upright:
            # peak 0.9: the two halves of a bar never quite meet, so it reads as a meter, not a lit row
            return from_both_ends(lambda h, w: self._render_up(h, w, scale, 0.9), rows, cols)
        return self._render_up(rows, cols, scale)

    def _render_up(self, rows, cols, scale, peak=1.0):
        self.noise.t = self.t * 1.6
        lev = self.noise.render(4, max(4, cols), scale)[1][:cols]
        lev = np.clip((lev - 0.15) * 1.3, 0, 1) * peak
        if rows == 1:
            return lev[None, :].astype(np.float32)
        h = lev * rows  # bulbs lit from the bottom, the top one partly, so bars glide instead of jumping
        r = (rows - 1 - np.arange(rows, dtype=np.float32))[:, None]
        g = np.clip(h[None, :] - r, 0, 1)
        return g.astype(np.float32)


class Fireflies(Pattern):
    """A few soft glows drifting slowly, each fading in and out."""
    grid = True

    def render(self, rows, cols, scale):
        n = max(3, int(rows * cols / 40))
        if getattr(self, "_n", None) != n:
            self.seed = self.rng.random((n, 5)) * 100
            self._n = n
        rr = np.arange(rows, dtype=np.float32)[:, None, None]
        cc = np.arange(cols, dtype=np.float32)[None, :, None]
        s = self.seed
        t = self.t
        fr = (0.5 + 0.5 * np.sin(t * 0.13 + s[:, 0])) * (rows - 1)
        fc = (0.5 + 0.5 * np.sin(t * 0.09 + s[:, 1])) * (cols - 1)
        glow = np.clip(np.sin(t * (0.5 + s[:, 2] % 0.6) + s[:, 3]), 0, 1) ** 2
        d2 = (rr - fr) ** 2 + (cc - fc) ** 2
        return np.clip((np.exp(-d2 / (1.3 * scale) ** 2) * glow).sum(axis=2), 0, 1).astype(np.float32)


class Lightning(Pattern):
    """Mostly dark, with sudden flickering flashes now and then. This flashes: XI Booking marks it as strobe."""
    grid = True

    def __init__(self):
        super().__init__()
        self.next_at, self.flash_t, self.cols_lit = 1.0, -9.0, None
        self.last_t = 0.0

    def render(self, rows, cols, scale):
        if self.t < self.last_t:
            self.next_at = self.t + 1.0
        self.last_t = self.t
        if self.t >= self.next_at:
            self.flash_t = self.t
            self.next_at = self.t + 1.2 + self.rng.random() * 3.5
            w = max(1, int(cols * (0.25 + 0.5 * self.rng.random()) * scale))
            start = self.rng.integers(0, max(1, cols - w + 1))
            self.cols_lit = (start, start + w)
        dt = self.t - self.flash_t
        g = np.zeros((rows, cols), np.float32)
        if 0 <= dt < 0.6 and self.cols_lit:
            flick = 1.0 if dt < 0.06 or 0.14 < dt < 0.2 else math.exp(-(dt - 0.2) * 6) * 0.5
            a, b = self.cols_lit
            g[:, a:b] = flick
            g = np.maximum(g, flick * 0.15)  # the whole sky glows a little
        return g


PATTERNS = {
    "Noise": Noise,
    "Caustics": Caustics,
    "Plasma": Plasma,
    "Stripes": Stripes,
    "Diagonal Stripes": DiagonalStripes,
    "Row Cascade (offset)": RowCascade,
    "Row Cascade (random)": RowCascadeRandom,
    "Row Wave": RowWave,
    "Column Rain": ColumnRain,
    "Scanner": Scanner,
    "Ripples": Ripples,
    "Sparkle": Sparkle,
    "Static": Static,
    "Breathe": Breathe,
    # Dec 16 (keep XI Booking's src/lib/lighting.ts PATTERNS in this order)
    "Fire": Fire,
    "Aurora": Aurora,
    "Lava Lamp": LavaLamp,
    "Spiral": Spiral,
    "Tunnel": Tunnel,
    "Radar Sweep": RadarSweep,
    "Checkerboard": Checkerboard,
    "Heartbeat": Heartbeat,
    "Twinkle": Twinkle,
    "Theater Chase": TheaterChase,
    "Snake": Snake,
    "Wipe": Wipe,
    "Bounce": Bounce,
    "Equalizer": Equalizer,
    "Fireflies": Fireflies,
    "Lightning": Lightning,
}
