package patterns

import (
	"math"
	"slices"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/rng"
)

// rowCascade runs a light along every row, each row starting a beat after the last.
func rowCascade(v []float64, rows, cols int, c Ctx) {
	n := float64(cols)
	if c.Upright { // bars on a wall are short: a longer tail, and the next light comes in as it leaves
		tail, period := wallTail(cols, c)
		head := c.T * 14 * pace(cols, c.Across)
		each(v, rows, cols, func(r, k float64) float64 {
			return cometLoop(head-r*(period/float64(rows))*c.Offset-k, period, tail, c.Across)
		})
		return
	}
	tail := 2.5 * c.Scale
	period := n + tail*4
	each(v, rows, cols, func(r, k float64) float64 {
		return comet(mod(c.T*14-r*(period/float64(rows))*c.Offset, period)-k, tail)
	})
}

// wallTail is the tail and the round trip of a light running along a short bar.
func wallTail(cols int, c Ctx) (tail, period float64) {
	tail = max(2.5, float64(cols)*0.25) * c.Scale
	if c.Across {
		return tail, float64(cols) + tail
	}
	return tail, float64(cols) + tail*2
}

// rowCascadeRandom is the same with each row's own timing and speed.
type rowCascadeRandom struct {
	rng      rng.PCG
	off, spd []float64
}

func (p *rowCascadeRandom) Clone() Drawer { c := *p; return &c }

func (p *rowCascadeRandom) Draw(v []float64, rows, cols int, c Ctx) {
	if len(p.off) != rows {
		p.off, p.spd = p.rng.Many(rows, 100, 0), p.rng.Many(rows, 0.9, 0.6)
	}
	tail := 2.5 * c.Scale
	period := float64(cols) + tail*4 + 6
	loop := c.T * 14 * pace(cols, c.Across)
	if c.Upright {
		tail, period = wallTail(cols, c)
	}
	each(v, rows, cols, func(r, k float64) float64 {
		off, spd := p.off[int(r)], p.spd[int(r)]
		if c.Upright {
			return cometLoop(loop*spd+off-k, period, tail, c.Across)
		}
		return comet(mod(c.T*14*spd+off, period)-k, tail)
	})
}

// rowWave fades whole rows up and down in sequence.
func rowWave(v []float64, rows, cols int, c Ctx) {
	each(v, rows, cols, func(r, _ float64) float64 {
		return smoothstep(0.2, 0.9, 0.5+0.5*math.Sin(c.T*2.5-r*0.7/c.Scale))
	})
}

// columnRain is drops falling down each column at random times.
type columnRain struct {
	rng      rng.PCG
	off, spd []float64
}

func (p *columnRain) Clone() Drawer { c := *p; return &c }

func (p *columnRain) Draw(v []float64, rows, cols int, c Ctx) {
	if len(p.off) != cols {
		p.off, p.spd = p.rng.Many(cols, 100, 0), p.rng.Many(cols, 1, 0.5)
	}
	bars := c.Gap[0] > 1.5 // a few bars, not a full grid: longer drops, closer together, so no bar stays dark
	tail := 1.8 * c.Scale
	period := float64(rows) + tail*4 + 8
	if bars {
		tail = max(1.8, float64(rows)*0.1) * c.Scale
		period = max(10, float64(rows)*0.7) + tail*2
	}
	each(v, rows, cols, func(r, k float64) float64 {
		at := c.T*7*p.spd[int(k)] + p.off[int(k)]
		if bars {
			return comet(mod(at-r, period), tail)
		}
		return comet(mod(at, period)-r, tail)
	})
}

// scanner is a soft upright bar sweeping back and forth.
func scanner(v []float64, rows, cols int, c Ctx) {
	at, wide := thereAndBack(c.T*0.35)*float64(cols-1), max(1.5, c.Gap[0]*0.55)*c.Scale
	each(v, rows, cols, func(_, k float64) float64 { return bell(k-at, wide) })
}

func thereAndBack(x float64) float64 {
	if x = mod(x, 2); x < 1 {
		return x
	}
	return 2 - x
}

// sparkle is random bulbs that flash and fade.
type sparkle struct {
	rng        rng.PCG
	g          []float64
	rows, cols int
	lastT      float64
}

func (p *sparkle) Clone() Drawer { c := *p; c.g = slices.Clone(p.g); return &c }

func (p *sparkle) Draw(v []float64, rows, cols int, c Ctx) {
	if p.rows != rows || p.cols != cols {
		p.g, p.rows, p.cols = make([]float64, rows*cols), rows, cols
	}
	dt := max(0, c.T-p.lastT)
	p.lastT = c.T
	fade := math.Exp(-dt * 3)
	for i := range p.g {
		p.g[i] *= fade
	}
	n := p.rng.Poisson(float64(rows*cols) * dt * 0.35 / c.Scale)
	at := make([]int, n)
	for i := range at {
		at[i] = p.rng.Intn(rows) * cols
	}
	for _, r := range at {
		p.g[r+p.rng.Intn(cols)] = 1
	}
	copy(v, p.g)
}

// static is TV-style noise, new about 12 times a second at speed 1.
type static struct {
	rng        rng.PCG
	v          []float64
	k          int
	rows, cols int
}

func (p *static) Clone() Drawer { c := *p; return &c }

func (p *static) Draw(v []float64, rows, cols int, c Ctx) {
	if k := int(c.T * 12); p.v == nil || k != p.k || rows != p.rows || cols != p.cols {
		p.v = make([]float64, rows*cols)
		for i := range p.v {
			p.v[i] = sq(p.rng.Float64())
		}
		p.k, p.rows, p.cols = k, rows, cols
	}
	copy(v, p.v)
}

// twinkle fades every bulb up and down on its own slow rhythm, like stars.
type twinkle struct {
	rng        rng.PCG
	ph, fq     []float64
	rows, cols int
}

func (p *twinkle) Clone() Drawer { c := *p; return &c }

func (p *twinkle) Draw(v []float64, rows, cols int, c Ctx) {
	if p.rows != rows || p.cols != cols {
		p.ph, p.fq = p.rng.Many(rows*cols, tau, 0), p.rng.Many(rows*cols, 0.9, 0.4)
		p.rows, p.cols = rows, cols
	}
	for i := range v {
		v[i] = math.Pow(0.5+0.5*math.Sin(c.T*p.fq[i]*2+p.ph[i]), 3*c.Scale)
	}
}

// snakeAt is where the n-th bulb is, going back and forth through the whole grid.
func snakeAt(n, cols int) int {
	r, k := n/cols, n%cols
	if r%2 == 1 {
		k = cols - 1 - k
	}
	return r*cols + k
}

// theaterChase is marquee lights: every third bulb on, stepping along.
func theaterChase(v []float64, _, cols int, c Ctx) {
	gap, step := max(2, pyRound(3*c.Scale)), int(c.T*8*pace(cols, c.Across))
	for n := range v {
		v[snakeAt(n, cols)] = 0
		if (n+step)%gap == 0 {
			v[snakeAt(n, cols)] = 1
		}
	}
}

// snake winds back and forth through every bulb.
func snake(v []float64, rows, cols int, c Ctx) {
	n := float64(rows * cols)
	tail := 4 * c.Scale
	if c.Upright {
		tail = max(4, n*0.06) * c.Scale
	}
	for i := range v {
		at := float64(i)
		if c.Across {
			v[snakeAt(i, cols)] = cometLoop(c.T*14*pace(cols, true)-at, n+tail, tail, true)
		} else {
			v[snakeAt(i, cols)] = comet(mod(c.T*20*tail/(4*c.Scale), n+10)-at, tail)
		}
	}
}

// wipe fills across from left to right, then empties the same way.
func wipe(v []float64, rows, cols int, c Ctx) {
	ph := mod(c.T*0.35, 2)
	soft := max(1, c.Gap[0]) // the edge is as wide as the space between lights, so bars fade in one by one
	edge := mod(ph, 1)*(float64(cols)+1+soft) - soft
	each(v, rows, cols, func(_, k float64) float64 {
		if lit := clip01((edge-k)/soft + 1); ph < 1 {
			return lit
		} else {
			return 1 - lit
		}
	})
}

// bounce is a bar of light going from top to bottom and back (side to side on a single row).
func bounce(v []float64, rows, cols int, c Ctx) {
	p := thereAndBack(c.T * 0.45)
	each(v, rows, cols, func(r, k float64) float64 {
		if rows == 1 {
			return bell(k-p*float64(cols-1), c.Scale)
		}
		return bell(r-p*float64(rows-1), max(0.9, c.Gap[1]*0.35)*c.Scale)
	})
}

// equalizer is bars rising and falling like a sound meter. On a wide zone of several rows (the array) each row rises
// from both ends toward the middle; on one row the brightness rises and falls; on a wall it rises from the bottom.
type equalizer struct{ noise noise }

func (p *equalizer) Clone() Drawer { return &equalizer{*p.noise.Clone().(*noise)} }

func (p *equalizer) Draw(v []float64, rows, cols int, c Ctx) {
	if cols > rows && rows > 1 && !c.Upright {
		// 0.9: the two halves of a bar never quite meet, so it reads as a meter, not a lit row
		fromBothEnds(v, rows, cols, func(v []float64, rows, cols int) { p.up(v, rows, cols, c, 0.9) })
		return
	}
	p.up(v, rows, cols, c, 1)
}

func (p *equalizer) up(v []float64, rows, cols int, c Ctx, peak float64) {
	wide := max(4, cols)
	lev := make([]float64, 4*wide)
	p.noise.Draw(lev, 4, wide, Ctx{T: c.T * 1.6, Scale: c.Scale})
	lev = lev[wide:]
	each(v, rows, cols, func(r, k float64) float64 {
		l := clip01((lev[int(k)]-0.15)*1.3) * peak
		if rows == 1 {
			return l
		}
		// bulbs lit from the bottom, the top one partly, so bars glide instead of jumping
		return clip01(l*float64(rows) - (float64(rows-1) - r))
	})
}

// fireflies is a few soft glows drifting slowly, each fading in and out.
type fireflies struct {
	rng  rng.PCG
	seed []float64 // five numbers each
}

func (p *fireflies) Clone() Drawer { c := *p; return &c }

func (p *fireflies) Draw(v []float64, rows, cols int, c Ctx) {
	n := max(3, rows*cols/40)
	if len(p.seed) != n*5 {
		p.seed = p.rng.Many(n*5, 100, 0)
	}
	fill(v, 0)
	for s := range slices.Chunk(p.seed, 5) {
		fr := (0.5 + 0.5*math.Sin(c.T*0.13+s[0])) * float64(rows-1)
		fc := (0.5 + 0.5*math.Sin(c.T*0.09+s[1])) * float64(cols-1)
		glow := sq(clip01(math.Sin(c.T*(0.5+mod(s[2], 0.6)) + s[3])))
		if glow == 0 {
			continue
		}
		for i := range v {
			v[i] += math.Exp(-(sq(float64(i/cols)-fr)+sq(float64(i%cols)-fc))/sq(1.3*c.Scale)) * glow
		}
	}
	for i := range v {
		v[i] = clip01(v[i])
	}
}

// lightning is mostly dark, with sudden flickering flashes. It flashes on purpose: XI Booking marks it as strobe.
type lightning struct {
	rng             rng.PCG
	nextAt, flashAt float64
	from, to        int
	lastT           float64
}

func (p *lightning) Clone() Drawer { c := *p; return &c }

func (p *lightning) Draw(v []float64, _, cols int, c Ctx) {
	if c.T < p.lastT {
		p.nextAt = c.T + 1
	}
	p.lastT = c.T
	if c.T >= p.nextAt {
		p.flashAt = c.T
		p.nextAt = c.T + 1.2 + p.rng.Float64()*3.5
		wide := max(1, int(float64(cols)*(0.25+0.5*p.rng.Float64())*c.Scale))
		p.from = p.rng.Intn(max(1, cols-wide+1))
		p.to = p.from + wide
	}
	fill(v, 0)
	dt := c.T - p.flashAt
	if dt < 0 || dt >= 0.6 || p.to == 0 {
		return
	}
	flick := 1.0
	if dt >= 0.06 && (dt <= 0.14 || dt >= 0.2) {
		flick = math.Exp(-(dt-0.2)*6) * 0.5
	}
	for i := range v {
		if k := i % cols; k >= p.from && k < p.to {
			v[i] = flick
		} else {
			v[i] = flick * 0.15 // the whole sky glows a little
		}
	}
}

// ---- made for walls of bars as much as for the array: random choices come from hash01, so the preview makes the same

// units is how many whole rows (bars) there are, or single lights when there is only one row, and each light's own.
func units(rows, cols int) (float64, func(r, k float64) float64) {
	if rows == 1 {
		return float64(cols), func(_, k float64) float64 { return k }
	}
	return float64(rows), func(r, _ float64) float64 { return r }
}

// barChase lights one whole bar after another.
func barChase(v []float64, rows, cols int, c Ctx) {
	n, unit := units(rows, cols)
	each(v, rows, cols, func(r, k float64) float64 { return math.Exp(-mod(c.T*3-unit(r, k), n) / (0.7 * c.Scale)) })
}

// barFill fills and drains every bar, one a little after the other.
func barFill(v []float64, rows, cols int, c Ctx) {
	n := float64(cols)
	each(v, rows, cols, func(r, k float64) float64 {
		level := (0.5 - 0.5*math.Cos(tau*(c.T*0.25-r/float64(rows)/c.Scale*c.Offset))) * n
		return clip01(level - (n - 1 - k))
	})
}

// pingPong is a dot bouncing from end to end of every bar, each at its own moment.
func pingPong(v []float64, rows, cols int, c Ctx) {
	wide := max(1, float64(cols)*0.09) * c.Scale
	each(v, rows, cols, func(r, k float64) float64 {
		return bell(k-math.Abs(2*mod(c.T*0.35+r*0.19*c.Offset, 1)-1)*float64(cols-1), wide)
	})
}

// burst shoots light from the middle of every bar out to both ends.
func burst(v []float64, rows, cols int, c Ctx) {
	mid := float64(cols-1) / 2
	each(v, rows, cols, func(r, k float64) float64 {
		return bell(math.Abs(k-mid)/max(mid, 1)-mod(c.T*0.7-r/float64(rows)*c.Offset, 1)*1.4, 0.22*c.Scale)
	})
}

// crossfire runs lights along the bars, every other bar the opposite way.
func crossfire(v []float64, rows, cols int, c Ctx) {
	n := float64(cols)
	tail := max(1.2, n*0.16) * c.Scale
	period := n + tail*2
	pos := mod(c.T*0.6, 1) * period
	run := func(at float64) float64 { return cometLoop(pos-at, period, tail, c.Across) }
	each(v, rows, cols, func(r, k float64) float64 {
		switch {
		case rows == 1:
			return max(run(k), run(n-1-k))
		case int(r)%2 == 1:
			return run(n - 1 - k)
		}
		return run(k)
	})
}

// swap has every other bar on, then they trade places with a soft crossfade.
func swap(v []float64, rows, cols int, c Ctx) {
	_, unit := units(rows, cols)
	group := float64(max(1, pyRound(c.Scale)))
	ph := 0.5 + 0.5*math.Sin(c.T*1.8)
	odd, even := smoothstep(0.15, 0.85, ph), smoothstep(0.15, 0.85, 1-ph)
	each(v, rows, cols, func(r, k float64) float64 {
		if int(unit(r, k)/group)%2 == 1 {
			return odd
		}
		return even
	})
}

// randomBars fades bars picked at random up and down.
func randomBars(v []float64, rows, cols int, c Ctx) {
	_, unit := units(rows, cols)
	each(v, rows, cols, func(r, k float64) float64 {
		u := unit(r, k)
		at := c.T*0.9/c.Scale + hash01(u, 3)
		n := math.Floor(at)
		if hash01(u, n+20) < 0.5 {
			return math.Sin(math.Pi * (at - n))
		}
		return 0
	})
}

// shootingStars sends a light with a tail down a bar now and then.
func shootingStars(v []float64, rows, cols int, c Ctx) {
	tail := max(1.2, float64(cols)*0.14) * c.Scale
	each(v, rows, cols, func(r, k float64) float64 {
		at := c.T*0.8*(0.7+0.6*hash01(r, 1)) + hash01(r, 2)*9
		n := math.Floor(at)
		if hash01(r, n+10) >= 0.6 {
			return 0
		}
		return comet((at-n)*(float64(cols)+tail*4)-k, tail)
	})
}
