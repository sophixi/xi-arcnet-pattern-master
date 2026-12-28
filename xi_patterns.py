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
    along = False  # True: rows are lines of lights (on a wall of bars: one bar per row, along its length)
    upright = False  # True: the lights hang on a wall, so "up" is up (Fire, Equalizer); False: the ceiling array
    reverses = False  # True: run with its clock backwards it's still a pattern (rings coming in, a spiral the other way)
    offset = 1.0  # how far each row runs behind the last: 0 = all together (patterns whose rows take turns)
    turns = True  # along patterns: False = running sideways or upside down makes no difference (sparkles)
    across = False  # True: an along pattern running from bar to bar: one row, and each cell is a whole bar
    wall = False  # True: a WallPattern
    gap = (1.0, 1.0)  # a layout's widest empty stretch between lights, across and down, in cells (1 = none)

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
    reverses = True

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


def comet_loop(d, period, tail, across):
    """A comet that comes round again every `period`. From bar to bar a whole bar is one step, so the next one fades in
    as the light gets there instead of popping on."""
    d = np.mod(d, period)
    v = comet(d, tail)
    return np.maximum(v, np.clip(1 - (period - d), 0, 1)) if across else v


def pace(cols, across):
    """From bar to bar there are far fewer steps than along a bar (16 sections): slowed down to take as long."""
    return cols / 16 if across else 1.0


class RowCascade(Pattern):
    """Offset stripes: a light runs along every row, each row starting a beat after the last."""
    grid = True
    along = True

    def render(self, rows, cols, scale):
        c = np.arange(cols, dtype=np.float32)[None, :]
        r = np.arange(rows, dtype=np.float32)[:, None]
        if self.upright:  # bars on a wall are short: a longer tail, and the next light comes in as it leaves
            tail = max(2.5, cols * 0.25) * scale
            period = cols + tail * (1 if self.across else 2)
            return comet_loop(self.t * 14 * pace(cols, self.across) - r * (period / rows) * self.offset - c, period, tail, self.across)
        tail = 2.5 * scale
        period = cols + tail * 4
        pos = np.mod(self.t * 14 - r * (period / rows) * self.offset, period)
        return comet(pos - c, tail)


class RowCascadeRandom(Pattern):
    """Like Row Cascade, but each row has its own random timing and speed."""
    grid = True
    along = True

    def render(self, rows, cols, scale):
        if getattr(self, "_rows", None) != rows:
            self.off = self.rng.random((rows, 1)) * 100
            self.spd = 0.6 + self.rng.random((rows, 1)) * 0.9
            self._rows = rows
        c = np.arange(cols, dtype=np.float32)[None, :]
        if self.upright:  # as Row Cascade (offset)
            tail = max(2.5, cols * 0.25) * scale
            return comet_loop(self.t * 14 * pace(cols, self.across) * self.spd + self.off - c, cols + tail * (1 if self.across else 2), tail, self.across)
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
        if self.gap[0] > 1.5:  # a few bars, not a full grid: longer drops, closer together, so no bar stays dark
            tail = max(1.8, rows * 0.1) * scale
            period = max(10.0, rows * 0.7) + tail * 2
            return comet(np.mod(self.t * 7 * self.spd + self.off - r, period), tail)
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
        v = np.exp(-((c - pos) / (max(1.5, self.gap[0] * 0.55) * scale)) ** 2)
        return np.broadcast_to(v, (rows, cols)).copy()


class Sparkle(Pattern):
    """Random bulbs flash and fade."""
    grid = True
    along = True
    turns = False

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
    along = True
    turns = False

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
    reverses = True

    def render(self, H, W, scale):
        x, y = _xy(H, W)
        a = np.arctan2(y, x)
        d = np.sqrt(x * x + y * y)
        v = 0.5 + 0.5 * np.sin(a * 3 + d * 14 / scale - self.t * 2.0)
        return smoothstep(0.35, 0.75, v)


class Tunnel(Pattern):
    """Rings rushing out of the centre, like flying down a tunnel."""
    reverses = True

    def render(self, H, W, scale):
        x, y = _xy(H, W)
        d = np.sqrt(x * x + y * y) + 0.05
        v = 0.5 + 0.5 * np.sin(TAU * (0.35 / (d * scale) + self.t * 0.6))
        return smoothstep(0.4, 0.8, v) * np.clip(d * 3, 0, 1)


class RadarSweep(Pattern):
    """A beam turning around the centre with a fading trail."""
    reverses = True

    def render(self, H, W, scale):
        x, y = _xy(H, W)
        if self.t < 0:  # backwards: the other way round, with the trail still behind the beam
            y = -y
        a = (np.arctan2(y, x) - abs(self.t) * 1.6) % TAU  # 0 at the beam, growing behind it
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
    along = True
    turns = False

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
    along = True

    def render(self, rows, cols, scale):
        r, c = _snake_order(rows, cols)
        gap = max(2, int(round(3 * scale)))
        step = int(self.t * 8 * pace(cols, self.across))
        on = ((np.arange(rows * cols) + step) % gap) == 0
        g = np.zeros((rows, cols), np.float32)
        g[r, c] = on
        return g


class Snake(Pattern):
    """A glowing snake winding back and forth through every bulb."""
    grid = True
    along = True

    def render(self, rows, cols, scale):
        n = rows * cols
        r, c = _snake_order(rows, cols)
        tail = (max(4.0, n * 0.06) if self.upright else 4.0) * scale
        g = np.zeros((rows, cols), np.float32)
        if self.across:
            g[r, c] = comet_loop(self.t * 14 * pace(cols, True) - np.arange(n), n + tail, tail, True)
            return g
        head = (self.t * 20 * tail / (4 * scale)) % (n + 10)
        d = head - np.arange(n)
        g[r, c] = comet(d, tail)
        return g


class Wipe(Pattern):
    """Fills across from left to right, then empties the same way."""
    grid = True

    def render(self, rows, cols, scale):
        ph = (self.t * 0.35) % 2
        soft = max(1.0, self.gap[0])  # the edge is as wide as the space between lights, so bars fade in one by one
        edge = (ph if ph < 1 else ph - 1) * (cols + 1 + soft) - soft
        cc = np.arange(cols, dtype=np.float32)[None, :]
        fill = np.clip((edge - cc) / soft + 1, 0, 1)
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
        v = np.exp(-((r - p * (rows - 1)) / (max(0.9, self.gap[1] * 0.35) * scale)) ** 2)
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


# ------------------------------------------------------------- Dec 28 ------
# Made for walls of bars as much as for the array. XI Booking's preview has the same maths (src/lib/lighting-preview.ts):
# change one, change both. Random choices come from hash01, so both make the same ones.
def hash01(a, b):
    """A repeatable 0-1 number for a pair of numbers (XI Booking's preview uses the same)."""
    s = np.sin(np.asarray(a, np.float64) * 127.1 + np.asarray(b, np.float64) * 311.7) * 43758.5453
    return s - np.floor(s)


def _rc(rows, cols):
    return np.arange(rows, dtype=np.float64)[:, None], np.arange(cols, dtype=np.float64)[None, :]


def _units(rows, cols):
    """(number of units, each light's unit): whole rows (bars), or single lights when there is only one row."""
    r, c = _rc(rows, cols)
    return (cols, np.broadcast_to(c, (rows, cols))) if rows == 1 else (rows, np.broadcast_to(r, (rows, cols)))


class BarChase(Pattern):
    """One whole bar (or row) after another lights up and fades."""
    grid = along = True

    def render(self, rows, cols, scale):
        n, u = _units(rows, cols)
        return np.exp(-np.mod(self.t * 3 - u, n) / (0.7 * scale))


class BarFill(Pattern):
    """Every bar fills up and drains again, one a little after the other."""
    grid = along = True

    def render(self, rows, cols, scale):
        r, c = _rc(rows, cols)
        level = (0.5 - 0.5 * np.cos(TAU * (self.t * 0.25 - r / rows / scale * self.offset))) * cols
        return np.clip(level - (cols - 1 - c), 0, 1)


class PingPong(Pattern):
    """A dot bouncing from end to end of every bar, each at its own moment."""
    grid = along = True

    def render(self, rows, cols, scale):
        r, c = _rc(rows, cols)
        p = np.abs(2 * np.mod(self.t * 0.35 + r * 0.19 * self.offset, 1) - 1) * (cols - 1)
        return np.exp(-((c - p) / (max(1.0, cols * 0.09) * scale)) ** 2)


class Burst(Pattern):
    """Light shoots from the middle of every bar out to both ends."""
    grid = along = reverses = True

    def render(self, rows, cols, scale):
        r, c = _rc(rows, cols)
        mid = (cols - 1) / 2
        d = np.abs(c - mid) / max(mid, 1)
        ph = np.mod(self.t * 0.7 - r / rows * self.offset, 1)
        return np.exp(-((d - ph * 1.4) / (0.22 * scale)) ** 2)


class Crossfire(Pattern):
    """Lights running along the bars, every other bar the opposite way."""
    grid = along = True

    def render(self, rows, cols, scale):
        r, c = _rc(rows, cols)
        tail = max(1.2, cols * 0.16) * scale
        period = cols + tail * 2
        pos = np.mod(self.t * 0.6, 1) * period

        def run(at):  # wraps, so a tail is still leaving as the next light comes in
            return comet_loop(pos - at, period, tail, self.across)
        if rows == 1:
            return np.maximum(run(c), run(cols - 1 - c))
        return run(np.where(r % 2 == 1, cols - 1 - c, np.broadcast_to(c, (rows, cols))))


class Swap(Pattern):
    """Every other bar on, then they trade places with a soft crossfade."""
    grid = along = True

    def render(self, rows, cols, scale):
        _, u = _units(rows, cols)
        k = max(1, int(round(scale)))
        ph = 0.5 + 0.5 * np.sin(self.t * 1.8)
        return smoothstep(0.15, 0.85, np.where(np.floor(u / k) % 2 == 1, ph, 1 - ph))


class RandomBars(Pattern):
    """Bars picked at random fade up and down."""
    grid = along = True

    def render(self, rows, cols, scale):
        _, u = _units(rows, cols)
        at = self.t * 0.9 / scale + hash01(u, 3)
        k = np.floor(at)
        return np.where(hash01(u, k + 20) < 0.5, np.sin(np.pi * (at - k)), 0.0)


class ShootingStars(Pattern):
    """Now and then a light with a tail shoots down a bar."""
    grid = along = True

    def render(self, rows, cols, scale):
        r, c = _rc(rows, cols)
        tail = max(1.2, cols * 0.14) * scale
        at = self.t * 0.8 * (0.7 + 0.6 * hash01(r, 1)) + hash01(r, 2) * 9
        k = np.floor(at)
        return comet((at - k) * (cols + tail * 4) - c, tail) * (hash01(r, k + 10) < 0.6)


def _narrow(H):
    """One line of lights (drawn at least 4 high): there is no up or down to use."""
    return H <= 8


def _unit_xy(H, W):
    """x and y both 0-1 across the whole picture."""
    return np.linspace(0, 1, W)[None, :], np.linspace(0, 1, H)[:, None]


class Wave(Pattern):
    """A ribbon of light waving up and down across the lights."""
    strands = (1,)

    def render(self, H, W, scale):
        x, y = _unit_xy(H, W)
        s = np.sin(TAU * (x / scale - self.t * 0.3))
        if _narrow(H):
            return np.broadcast_to(0.5 + 0.5 * s if len(self.strands) == 1 else s * s, (H, W))
        v = np.zeros((H, W))
        for k in self.strands:
            v = np.maximum(v, np.exp(-((y - 0.5 - 0.36 * s * k) / 0.15) ** 2))
        return v


class Weave(Wave):
    """Two ribbons crossing over and under each other."""
    strands = (1, -1)


class Curtain(Pattern):
    """Opens from the middle out to the sides, then closes again."""
    def render(self, H, W, scale):
        x, _ = _unit_xy(H, W)
        d = np.abs(x - 0.5) * 2
        o = 0.4 + (0.5 - 0.5 * np.cos(self.t * 0.9)) * 0.95  # never quite shut, so the stage is never dark
        return np.broadcast_to(1 - smoothstep(o - 0.35 * scale, o, d), (H, W))


class Diamonds(Pattern):
    """Diamond shapes growing out of the centre."""
    reverses = True

    def render(self, H, W, scale):
        x, y = _xy(H, W)
        d = np.abs(x) + np.abs(y)
        return smoothstep(0.3, 0.7, 0.5 + 0.5 * np.sin(TAU * (d * 1.8 / scale - self.t * 0.6)))


class Rise(Pattern):
    """A band of light climbing from the bottom to the top with a soft tail (along the length on the array)."""
    def render(self, H, W, scale):
        x, y = _unit_xy(H, W)
        d = (1 - x) if _narrow(H) or not self.upright else y
        d = d - (1.1 - 1.9 * np.mod(self.t * 0.35, 1))
        v = np.where(d >= 0, np.exp(-d / (0.22 * scale)), np.exp(-(d / 0.05) ** 2))
        return np.broadcast_to(v, (H, W))


class Gradient(Pattern):
    """A slow, smooth blend drifting across everything. Best with several colours."""
    def render(self, H, W, scale):
        x, y = _unit_xy(H, W)
        u = (x * 0.7 + (0 if _narrow(H) else y * 0.4)) / scale - self.t * 0.12
        return np.broadcast_to(np.abs(2 * np.mod(u, 1) - 1), (H, W))


class Kaleidoscope(Pattern):
    """Mirrored shapes folding in and out."""
    def render(self, H, W, scale):
        x, y = _xy(H, W)
        t = self.t
        a, b = np.abs(x) * 7 / scale, np.abs(y) * 7 / scale
        return smoothstep(0.35, 0.8, 0.5 + 0.5 * np.sin(a + t + 1.5 * np.sin(b * 1.3 - t * 0.7)) * np.cos(b - t * 0.6))


class Pendulum(Pattern):
    """A beam swinging from the top like a spotlight."""
    def render(self, H, W, scale):
        x, y = _unit_xy(H, W)
        swing = np.sin(self.t * 1.3)
        if _narrow(H):
            return np.broadcast_to(np.exp(-((x - 0.5 - 0.5 * swing) / (0.13 * scale)) ** 2), (H, W))
        a = np.arctan2((x - 0.5) * 1.25, y + 0.25)
        return np.exp(-((a - 0.75 * swing) / (0.2 * scale)) ** 2)


# ------------------------------------------------------------- colours ------
class WallPattern(Pattern):
    """Made for the way the stage's bars hang (Sophi, Dec 27: "patterns that take advantage of how they are laid out"):
    two rows of bars, side by side, at different heights. render(s, scale) works out every light from where it is:

    s.a   0-1 across the wall (the same for a whole bar)   s.d     0 in the middle, 1 at both sides
    s.y   0-1 down the wall, the real height               s.p     0-1 down its own bar
    s.k   which column of bars, of s.n                     s.low   1 in the bottom row of bars, 0 in the top one

    See wall_places in xi_core.py for the array and rows of single lights. `flip` = the look is turned upside down or
    runs the other way; the engine turns y and p over, patterns that go round or out read s.flip."""
    wall = True


def wall_run(u, tail):
    """A light with a tail that comes round again when u passes 1; the next one fades in."""
    return np.maximum(np.exp(-u / tail), np.exp(-(((1 - u) / 0.05) ** 2)))


class Chevron(WallPattern):
    """V shapes running down the wall, the point in the middle."""
    def render(self, s, scale):
        return wall_run(np.mod(self.t * 0.45 - s.y + 0.35 * (1 - s.d), 1), 0.2 * scale)


class CenterOut(WallPattern):
    """Whole bars light from the middle out to the sides, or from the sides in."""
    def render(self, s, scale):
        return wall_run(np.mod(self.t * 0.5 - 0.7 * (1 - s.d if s.flip else s.d), 1), 0.22 * scale)


class CallAndAnswer(WallPattern):
    """The top row hits twice, then the bottom row answers."""
    def render(self, s, scale):
        u = np.mod(self.t * 0.25 - 0.5 * s.low, 1)
        hit = np.mod(u, 0.25)
        return np.where(u < 0.5, smoothstep(0, 0.02, hit), 1.0) * np.exp(-np.where(u < 0.5, hit, u - 0.25) / (0.09 * scale))


class Pour(WallPattern):
    """Light runs down a top bar and drops into the one below it, each column at its own moment."""
    def render(self, s, scale):
        tail = 0.15 * scale
        at = np.mod(self.t * 0.32 + hash01(s.k, 1), 1) * (1.15 + 3 * tail) - 0.08 - s.y
        return np.where(at >= 0, np.exp(-np.abs(at) / tail), np.exp(-((at / 0.03) ** 2)))


class Carousel(WallPattern):
    """Two lights chasing each other round the wall, along the top row and back along the bottom."""
    def render(self, s, scale):
        at = np.where(s.low, 2 * s.n - 1 - s.k, s.k) / (2.0 * s.n)
        return wall_run(np.mod(self.t * 0.4 + 2 * (at if s.flip else -at), 1), 0.2 * scale)


class Build(WallPattern):
    """The whole wall fills up from the bottom over 8 seconds, then drops: for the build before a drop."""
    def render(self, s, scale):
        level = np.mod(self.t / 8, 1)
        behind = level * 1.2 - (0.75 * (1 - s.y) + 0.25 * s.d)
        lit = smoothstep(0, 0.06, behind) * (0.45 + 0.55 * np.exp(-np.maximum(behind, 0) / (0.2 * scale)))
        return np.maximum(lit, smoothstep(0.84, 0.94, level)) * (1 - smoothstep(0.97, 1, level))


class Scissors(WallPattern):
    """Two beams across the wall, crossing in the middle, opening and closing."""
    def render(self, s, scale):
        lean = np.cos(self.t * 0.7) * (s.a - 0.5)
        off = np.minimum(np.abs(s.y - 0.5 - lean), np.abs(s.y - 0.5 + lean))
        return np.exp(-((off / (0.13 * scale)) ** 2))


class Pinch(WallPattern):
    """Light comes in from the top and the bottom, meets between the two rows and goes back out."""
    def render(self, s, scale):
        at = np.abs(2 * np.mod(self.t * 0.3 - 0.12 * s.d, 1) - 1)
        return np.exp(-(((np.abs(2 * s.y - 1) - at) / (0.24 * scale)) ** 2))


class Wings(WallPattern):
    """A band of light that flaps: the sides go up as the middle goes down."""
    def render(self, s, scale):
        at = 0.5 + 0.42 * np.sin(self.t * 1.1) * (1 - 2 * s.d)
        return np.exp(-(((s.y - at) / (0.2 * scale)) ** 2))


class Candles(WallPattern):
    """Every bar glows from the bottom, slowly rising and sinking. Never dark: a steady look for bands."""
    def render(self, s, scale):
        h = TAU * hash01(s.k * 2 + s.low, 5)
        level = (0.5 + 0.16 * np.sin(self.t * 0.6 + h) + 0.08 * np.sin(self.t * 1.7 + 2.3 * h)) * scale
        return 0.08 + 0.92 * (1 - smoothstep(level - 0.35, level + 0.1, 1 - s.p))


class Pillars(WallPattern):
    """Slow light moving between the middle bars and the outside ones. Never dark: a steady look for bands."""
    def render(self, s, scale):
        return 0.2 + 0.8 * (0.5 + 0.5 * np.cos(TAU * (self.t * 0.12 - s.d * 0.5 / scale))) ** 2


class Stabs(WallPattern):
    """Bars picked at random hit hard and fade (flashes on purpose)."""
    def render(self, s, scale):
        at = self.t * 2.2
        k = np.floor(at)
        return (hash01(s.k * 2 + s.low, k + 40) < 0.4) * np.exp(-(at - k) / (0.25 * scale))


def pick_smooth(pal, w, u, wrap):
    """Colours blended into each other: `u` 0-1 along the palette, each colour at the middle of its share."""
    n = len(pal)
    cum = np.concatenate([[0.0], np.cumsum(w)])
    mid = (cum[:-1] + cum[1:]) / 2
    if wrap:
        u = np.mod(u, 1.0)
        mid = np.concatenate([[mid[-1] - 1], mid, [mid[0] + 1]])
        pal = np.concatenate([pal[-1:], pal, pal[:1]])
    return np.stack([np.interp(u, mid, pal[:, k]) for k in range(3)], axis=-1) if n > 1 else np.broadcast_to(pal[0], u.shape + (3,))


def pick_hard(pal, w, u, wrap):
    """The same with clean edges between colours."""
    u = np.mod(u, 1.0) if wrap else np.clip(u, 0, 1)
    k = np.searchsorted(np.cumsum(w), u + 1e-9, side="right")
    return pal[np.minimum(k, len(pal) - 1)]


def colour_lights(v, look, x, y, unit, cell, t):
    """A pattern's brightness (0-1) as colour, light by light. `look` is xi_core's look: color (the main colour),
    colors (more of them), amounts (each one's share), color2 (the background, where the pattern is dark), colorBy
    (where each colour shows), colorEvery (seconds between changes, 0 = still) and colorBlend. x, y: each light's place 0-1;
    unit: its bar; cell: any number of its own; t: the colour clock in seconds. Returns ... x 3 in the palette's own
    channel order. low and high (0-1): the pattern's darkest and brightest; above 0 it never goes dark: each light
    holds its own colour at `low`, or a background that isn't black does. XI Booking's src/lib/lighting-colours.ts is the same in TypeScript: change one, change both."""
    pal, bg = np.asarray(look["pal"], np.float64), np.asarray(look["bg"], np.float64)
    v = np.clip(np.asarray(v, np.float64), 0, 1)
    low, high = look.get("low", 0.0), look.get("high", 1.0)
    floor = low / high if high > 0 else 0.0

    def held(c, k):
        """Colour c where the pattern is at brightness k, over what shows where it's dark."""
        dark = c * floor if not bg.any() else bg * max(1.0, floor * 255 / bg.max())
        return (dark + (c - dark) * k[..., None]) * high
    n = len(pal)
    amounts = np.asarray(look["amounts"], np.float64)
    w = amounts / amounts.sum()
    by, every, soft = look["colorBy"], float(look["colorEvery"]), look["colorBlend"] != "hard"
    if n == 1 or by == "brightness":
        if n > 1 and not soft:
            c = pick_hard(pal[::-1], w[::-1], v, False)
            return held(c, np.minimum(1.0, v * 4))
        stops = np.concatenate([[0.0], np.cumsum(w[::-1])])
        cols = np.concatenate([pal[-1:], pal[::-1]])  # up to the first share, the lowest colour comes up from the dark
        return held(np.stack([np.interp(v, stops, cols[:, k]) for k in range(3)], axis=-1), np.minimum(1.0, v / stops[1]))
    step = t / every if every > 0 else 0.0
    if by in ("across", "up"):
        u = (np.asarray(x, np.float64) if by == "across" else 1 - np.asarray(y, np.float64)) - step / n
        c = (pick_smooth if soft else pick_hard)(pal, w, u, every > 0)
    else:
        seq = np.repeat(np.arange(n), amounts.astype(int))
        m = len(seq)
        k0 = math.floor(step)
        f = step - k0
        f = float(smoothstep(0.5, 1.0, f)) if soft and every > 0 else 0.0

        def at(k):
            if by == "bars":
                return pal[seq[np.mod(np.asarray(unit) - k, m).astype(int)]]
            if by == "mixed":
                return pal[seq[np.minimum(m - 1, np.floor(hash01(cell, k % 1009) * m)).astype(int)]]
            return np.broadcast_to(pal[seq[int(k % m)]], v.shape + (3,))  # "time": all together
        c = at(k0)
        if f > 0:
            c = c + (at(k0 + 1) - c) * f
    return held(c, v)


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
    # Dec 28
    "Bar Chase": BarChase,
    "Bar Fill": BarFill,
    "Ping Pong": PingPong,
    "Burst": Burst,
    "Crossfire": Crossfire,
    "Swap": Swap,
    "Random Bars": RandomBars,
    "Shooting Stars": ShootingStars,
    "Wave": Wave,
    "Weave": Weave,
    "Curtain": Curtain,
    "Diamonds": Diamonds,
    "Rise": Rise,
    "Gradient": Gradient,
    "Kaleidoscope": Kaleidoscope,
    "Pendulum": Pendulum,
    "Chevron": Chevron,
    "Center Out": CenterOut,
    "Call and Answer": CallAndAnswer,
    "Pour": Pour,
    "Carousel": Carousel,
    "Build": Build,
    "Scissors": Scissors,
    "Pinch": Pinch,
    "Wings": Wings,
    "Candles": Candles,
    "Pillars": Pillars,
    "Stabs": Stabs,
}
