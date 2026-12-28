// Package patterns draws the built-in patterns and paints their colours. It is xi_patterns.py in Go, and XI Booking's
// preview (src/lib/lighting-preview.ts) has the same maths: a change to one is a change to all.
package patterns

import (
	"math"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/rng"
)

const tau = 2 * math.Pi

// Ctx is what a pattern is drawn from, besides its size.
type Ctx struct {
	T, Scale float64    // the pattern's own clock in seconds, and the size of its shapes
	Upright  bool       // the lights hang on a wall, so "up" is up; false = the ceiling array
	Across   bool       // running from bar to bar: one row, and each cell is a whole bar
	Offset   float64    // how far each row runs behind the last: 0 = all together
	Gap      [2]float64 // the widest empty stretch between lights, across and down, in cells (1 = none)
}

// Drawer is one running pattern. Draw fills v (rows x cols, row by row) with brightness, about 0 to 1. A smooth pattern
// gets the size of a picture; a Grid pattern gets one cell a light.
type Drawer interface {
	Draw(v []float64, rows, cols int, c Ctx)
	Clone() Drawer
}

// Kind is what the app knows about a pattern.
type Kind struct {
	Name     string
	Grid     bool // drawn light by light; false = a smooth picture, shrunk to the lights
	Along    bool // rows are lines of lights: on a wall of bars, one bar a row, along its length
	Reverses bool // with its clock backwards it's still a pattern
	Fixed    bool // Along, but sideways or upside down makes no difference (sparkles)
	New      func() Drawer
	Wall     func(t, scale float64, w *Wall, i int) float64 // made for the wall: worked out light by light, no grid
}

// All is every pattern in the order of the playlist. Keep it in step with xi_patterns.py PATTERNS.
var All = []Kind{
	{Name: "Noise", New: func() Drawer { return &noise{rng: rng.New()} }},
	{Name: "Caustics", New: plain(caustics)},
	{Name: "Plasma", New: plain(plasma)},
	{Name: "Stripes", New: plain(stripes(0))},
	{Name: "Diagonal Stripes", New: plain(stripes(35))},
	{Name: "Row Cascade (offset)", Grid: true, Along: true, New: plain(rowCascade)},
	{Name: "Row Cascade (random)", Grid: true, Along: true, New: func() Drawer { return &rowCascadeRandom{rng: rng.New()} }},
	{Name: "Row Wave", Grid: true, New: plain(rowWave)},
	{Name: "Column Rain", Grid: true, New: func() Drawer { return &columnRain{rng: rng.New()} }},
	{Name: "Scanner", Grid: true, New: plain(scanner)},
	{Name: "Ripples", Reverses: true, New: plain(ripples)},
	{Name: "Sparkle", Grid: true, Along: true, Fixed: true, New: func() Drawer { return &sparkle{rng: rng.New()} }},
	{Name: "Static", Grid: true, Along: true, Fixed: true, New: func() Drawer { return &static{rng: rng.New()} }},
	{Name: "Breathe", New: plain(breathe)},
	{Name: "Fire", New: newFire},
	{Name: "Aurora", New: plain(aurora)},
	{Name: "Lava Lamp", New: plain(lavaLamp)},
	{Name: "Spiral", Reverses: true, New: plain(spiral)},
	{Name: "Tunnel", Reverses: true, New: plain(tunnel)},
	{Name: "Radar Sweep", Reverses: true, New: plain(radarSweep)},
	{Name: "Checkerboard", New: plain(checkerboard)},
	{Name: "Heartbeat", New: plain(heartbeat)},
	{Name: "Twinkle", Grid: true, Along: true, Fixed: true, New: func() Drawer { return &twinkle{rng: rng.New()} }},
	{Name: "Theater Chase", Grid: true, Along: true, New: plain(theaterChase)},
	{Name: "Snake", Grid: true, Along: true, New: plain(snake)},
	{Name: "Wipe", Grid: true, New: plain(wipe)},
	{Name: "Bounce", Grid: true, New: plain(bounce)},
	{Name: "Equalizer", Grid: true, New: func() Drawer { return &equalizer{noise: noise{rng: rng.New()}} }},
	{Name: "Fireflies", Grid: true, New: func() Drawer { return &fireflies{rng: rng.New()} }},
	{Name: "Lightning", Grid: true, New: func() Drawer { return &lightning{rng: rng.New(), nextAt: 1, flashAt: -9} }},
	{Name: "Bar Chase", Grid: true, Along: true, New: plain(barChase)},
	{Name: "Bar Fill", Grid: true, Along: true, New: plain(barFill)},
	{Name: "Ping Pong", Grid: true, Along: true, New: plain(pingPong)},
	{Name: "Burst", Grid: true, Along: true, Reverses: true, New: plain(burst)},
	{Name: "Crossfire", Grid: true, Along: true, New: plain(crossfire)},
	{Name: "Swap", Grid: true, Along: true, New: plain(swap)},
	{Name: "Random Bars", Grid: true, Along: true, New: plain(randomBars)},
	{Name: "Shooting Stars", Grid: true, Along: true, New: plain(shootingStars)},
	{Name: "Wave", New: plain(wave)},
	{Name: "Weave", New: plain(weave)},
	{Name: "Curtain", New: plain(curtain)},
	{Name: "Diamonds", Reverses: true, New: plain(diamonds)},
	{Name: "Rise", New: plain(rise)},
	{Name: "Gradient", New: plain(gradient)},
	{Name: "Kaleidoscope", New: plain(kaleidoscope)},
	{Name: "Pendulum", New: plain(pendulum)},
	{Name: "Chevron", Wall: chevron},
	{Name: "Center Out", Wall: centerOut},
	{Name: "Call and Answer", Wall: callAndAnswer},
	{Name: "Pour", Wall: pour},
	{Name: "Carousel", Wall: carousel},
	{Name: "Build", Wall: build},
	{Name: "Scissors", Wall: scissors},
	{Name: "Pinch", Wall: pinch},
	{Name: "Wings", Wall: wings},
	{Name: "Candles", Wall: candles},
	{Name: "Pillars", Wall: pillars},
	{Name: "Stabs", Wall: stabs},
}

var byName = func() map[string]*Kind {
	m := map[string]*Kind{}
	for i := range All {
		m[All[i].Name] = &All[i]
	}
	return m
}()

// Find is the pattern with this name, nil when there is none.
func Find(name string) *Kind { return byName[name] }

// plain wraps a pattern that remembers nothing from frame to frame.
func plain(f plainPattern) func() Drawer { return func() Drawer { return f } }

type plainPattern func(v []float64, rows, cols int, c Ctx)

func (f plainPattern) Draw(v []float64, rows, cols int, c Ctx) { f(v, rows, cols, c) }
func (f plainPattern) Clone() Drawer                           { return f }

// each fills the grid from a function of row and column.
func each(v []float64, rows, cols int, f func(r, c float64) float64) {
	for r := range rows {
		for c := range cols {
			v[r*cols+c] = f(float64(r), float64(c))
		}
	}
}

// mod is Python's: never negative for a positive n.
func mod(a, n float64) float64 {
	m := math.Mod(a, n)
	if m < 0 {
		m += n
	}
	return m
}

func clip01(x float64) float64       { return min(max(x, 0), 1) }
func sq(x float64) float64           { return x * x }

// bell is 1 at 0, falling away to both sides over about w.
func bell(d, w float64) float64 { return math.Exp(-sq(d / w)) }

func smoothstep(e0, e1, x float64) float64 {
	t := clip01((x - e0) / (e1 - e0))
	return t * t * (3 - 2*t)
}

// pyRound rounds halves to the even number, as Python does.
func pyRound(x float64) int { return int(math.RoundToEven(x)) }

// line is n numbers spread evenly from a to b, in the 32-bit precision the Python app works them out in.
func line(a, b float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		x := a
		if n > 1 {
			x = a + float64(i)*((b-a)/float64(n-1))
		}
		out[i] = float64(float32(x))
	}
	return out
}

// centred is x across and y down, 0 in the middle, both about -0.5 to 0.5 on the short side.
func centred(rows, cols int) (x, y []float64) {
	aspect := float64(cols) / float64(max(1, rows))
	return line(-aspect/2, aspect/2, cols), line(-0.5, 0.5, rows)
}

// hash01 is a repeatable 0-1 number for a pair of numbers (XI Booking's preview uses the same).
func hash01(a, b float64) float64 {
	s := math.Sin(a*127.1+b*311.7) * 43758.5453
	return s - math.Floor(s)
}

// comet is the brightness at d behind a light's head (at 0), with a tail behind it.
func comet(d, tail float64) float64 {
	if d < 0 || d >= tail*4 {
		return 0
	}
	return math.Exp(-d / max(0.3, tail))
}

// cometLoop is a comet that comes round again every period. From bar to bar a whole bar is one step, so the next one
// fades in as the light gets there instead of popping on.
func cometLoop(d, period, tail float64, across bool) float64 {
	d = mod(d, period)
	v := comet(d, tail)
	if across {
		v = max(v, clip01(1-(period-d)))
	}
	return v
}

// pace slows a pattern down from bar to bar, where there are far fewer steps than along a bar of 16 sections.
func pace(cols int, across bool) float64 {
	if across {
		return float64(cols) / 16
	}
	return 1
}

// narrow is a single line of lights (drawn at least 4 high): there is no up or down to use.
func narrow(rows int) bool { return rows <= 8 }
