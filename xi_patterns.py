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


class Pattern:
    grid = False  # True: render(rows, cols); False: render(H, W)

    def __init__(self):
        self.t = 0.0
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
}
