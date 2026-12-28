package patterns

import (
	"math"
	"slices"
)

// RGB is a colour, 0 to 255 each.
type RGB [3]float64

// Paint is a look's colours, made ready once for all lights of a frame.
type Paint struct {
	pal, back []RGB // the colours, and the same backwards (the brightest end last)
	bg        RGB   // where the pattern is dark, unless it's black: then each light's own colour at `floor`
	hasBG     bool
	floor     float64 // the darkest, as a part of the brightest
	high      float64 // the brightest
	w, wBack  []float64
	seq       []int // each colour as many times as its amount
	by        string
	soft      bool
	moves     bool // the colours change over time
	step      float64
}

// NewPaint sets out the colours: pal the main colour and the others, amounts each one's share, by where each colour
// shows, every the seconds between changes (0 = still), low
// and high the pattern's darkest and brightest (0-1), and t the colour clock. XI Booking's
// src/lib/lighting-colours.ts and xi_patterns.py colour_lights do the same: change one, change all.
func NewPaint(pal []RGB, amounts []int, bg RGB, by string, every float64, soft bool, low, high, t float64) *Paint {
	p := &Paint{pal: pal, by: by, soft: soft, moves: every > 0, high: high}
	if high > 0 {
		p.floor = low / high
	}
	if most := max(bg[0], bg[1], bg[2]); most > 0 { // a dark colour is lifted to the darkest
		p.hasBG, p.bg = true, scaled(bg, max(1, p.floor*255/most))
	}
	total := 0
	for _, a := range amounts {
		total += a
	}
	for i, a := range amounts {
		p.w = append(p.w, float64(a)/float64(total))
		for range a {
			p.seq = append(p.seq, i)
		}
	}
	p.back, p.wBack = slices.Clone(pal), slices.Clone(p.w)
	slices.Reverse(p.back)
	slices.Reverse(p.wBack)
	if every > 0 {
		p.step = t / every
	}
	return p
}

// Light is the colour of a light with brightness v. x, y: its place 0-1; unit: its bar; cell: any number of its own.
func (p *Paint) Light(v, x, y float64, unit, cell int) RGB {
	v = clip01(v)
	n := len(p.pal)
	if n == 1 || p.by == "brightness" {
		if n > 1 && !p.soft {
			return p.held(pickHard(p.back, p.wBack, v), min(1, v*4))
		}
		return p.byBrightness(v)
	}
	var c RGB
	if p.by == "across" || p.by == "up" {
		u := x
		if p.by == "up" {
			u = 1 - y
		}
		u -= p.step / float64(n)
		switch {
		case p.soft:
			c = pickSoft(p.pal, p.w, u, p.moves)
		case p.moves:
			c = pickHard(p.pal, p.w, mod(u, 1))
		default:
			c = pickHard(p.pal, p.w, clip01(u))
		}
		return p.held(c, v)
	}
	k := math.Floor(p.step)
	c = p.inTurn(k, unit, cell)
	if p.soft && p.moves {
		if f := smoothstep(0.5, 1, p.step-k); f > 0 {
			c = mix(c, p.inTurn(k+1, unit, cell), f)
		}
	}
	return p.held(c, v)
}

// inTurn is a light's colour at the k-th change: one per bar, mixed light by light, or all together.
func (p *Paint) inTurn(k float64, unit, cell int) RGB {
	m := float64(len(p.seq))
	at := mod(k, m)
	switch p.by {
	case "bars":
		at = mod(float64(unit)-k, m)
	case "mixed":
		at = min(m-1, math.Floor(hash01(float64(cell), mod(k, 1009))*m))
	}
	return p.pal[p.seq[int(at)]]
}

// byBrightness runs through the colours to the main one: the brighter, the further along. Up to the first one's share
// it comes up from the dark.
func (p *Paint) byBrightness(v float64) RGB {
	first := p.wBack[0]
	if v < first {
		return p.held(p.back[0], v/first)
	}
	at := first
	for i := 1; i < len(p.back); i++ {
		next := at + p.wBack[i]
		if v < next {
			return p.held(mix(p.back[i-1], p.back[i], (v-at)/p.wBack[i]), 1)
		}
		at = next
	}
	return p.held(p.pal[0], 1)
}

// held is colour c where the pattern is at brightness k, over what shows where it's dark.
func (p *Paint) held(c RGB, k float64) RGB {
	dark := p.bg
	if !p.hasBG {
		dark = scaled(c, p.floor)
	}
	return scaled(mix(dark, c, k), p.high)
}

func scaled(c RGB, k float64) RGB { return RGB{c[0] * k, c[1] * k, c[2] * k} }

func mix(a, b RGB, k float64) RGB {
	return RGB{a[0] + (b[0]-a[0])*k, a[1] + (b[1]-a[1])*k, a[2] + (b[2]-a[2])*k}
}

// pickSoft blends colours into each other: u 0-1 along them, each at the middle of its share.
func pickSoft(pal []RGB, w []float64, u float64, wrap bool) RGB {
	n := len(pal)
	last := 1 - w[n-1]/2
	if wrap {
		u = mod(u, 1)
		if first := w[0] / 2; u < first {
			return mix(pal[n-1], pal[0], (u-(last-1))/(first-(last-1)))
		} else if u > last {
			return mix(pal[n-1], pal[0], (u-last)/(first+1-last))
		}
	}
	mid, start := w[0]/2, 0.0
	if u <= mid {
		return pal[0]
	}
	for i := 1; i < n; i++ {
		start += w[i-1]
		next := start + w[i]/2
		if u < next {
			return mix(pal[i-1], pal[i], (u-mid)/(next-mid))
		}
		mid = next
	}
	return pal[n-1]
}

// pickHard is the same with clean edges.
func pickHard(pal []RGB, w []float64, u float64) RGB {
	sum := 0.0
	for i := range pal {
		if sum += w[i]; u+1e-9 < sum {
			return pal[i]
		}
	}
	return pal[len(pal)-1]
}
