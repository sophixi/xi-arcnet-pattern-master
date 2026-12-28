package patterns

import (
	"math"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/img"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/rng"
)

// noise is flowing smooth noise: two layers of random dots drifting through time, blended.
type noise struct {
	rng    rng.PCG
	scale  float64
	l1, l2 lattice
	resize img.Resizer
	a, b   []float64
}

type lattice struct {
	rows, cols int
	v          []float64 // 96 pictures of rows x cols
}

const latticeSteps = 96

func (n *noise) lattice(rows, cols int) lattice {
	l := lattice{rows, cols, make([]float64, latticeSteps*rows*cols)}
	for i := range l.v {
		l.v[i] = float64(n.rng.Float32())
	}
	return l
}

func (n *noise) Clone() Drawer {
	c := *n
	c.resize, c.a, c.b = img.Resizer{}, nil, nil
	return &c
}

// layer is the lattice at moment u as a rows x cols picture.
func (n *noise) layer(dst *[]float64, l lattice, u float64, rows, cols int) []float64 {
	size := l.rows * l.cols
	at := math.Floor(u)
	f := u - at
	f = f * f * (3 - 2*f)
	i := int(mod(at, latticeSteps))
	now, next := l.v[i*size:(i+1)*size], l.v[(i+1)%latticeSteps*size:]
	dots := make([]float64, size)
	for k := range dots {
		dots[k] = now[k]*(1-f) + next[k]*f
	}
	if len(*dst) != rows*cols {
		*dst = make([]float64, rows*cols)
	}
	n.resize.Floats(*dst, dots, l.cols, l.rows, cols, rows, img.Cubic)
	return *dst
}

func (n *noise) Draw(v []float64, rows, cols int, c Ctx) {
	if n.scale != c.Scale {
		a := max(2, pyRound(3*c.Scale))
		n.l1 = n.lattice(a+1, pyRound(float64(a)*3)+1)
		n.l2 = n.lattice(2*a+1, pyRound(float64(a)*6)+1)
		n.scale = c.Scale
	}
	a := n.layer(&n.a, n.l1, c.T*0.6, rows, cols)
	b := n.layer(&n.b, n.l2, c.T*1.1+40, rows, cols)
	for i := range v {
		v[i] = clip01((0.65*a[i]+0.35*b[i]-0.5)*2.2 + 0.5)
	}
}

// caustics is light through water: a bright wandering web.
func caustics(v []float64, rows, cols int, c Ctx) {
	spread := func(xs []float64) {
		for i, x := range xs { // in 32 bits, as the Python app does: the web is that sensitive
			f := float32(float32(x)*float32(c.Scale)) * float32(0.45)
			xs[i] = float64(float32(mod(float64(f*float32(tau)), float64(float32(tau)))) - 250)
		}
	}
	px, py := line(0, float64(cols)/float64(rows), cols), line(0, 1, rows)
	spread(px)
	spread(py)
	const inten = 0.005
	t := c.T*0.5 + 23
	for r, y := range py {
		for k, x := range px {
			ix, iy, sum := x, y, 1.0
			for n := range 5 {
				tt := t * (1 - 3.5/float64(n+1))
				ix, iy = x+math.Cos(tt-ix)+math.Sin(tt+iy), y+math.Sin(tt-iy)+math.Cos(tt+ix)
				dx, dy := x/(math.Sin(ix+tt)/inten), y/(math.Cos(iy+tt)/inten)
				sum += 1 / math.Sqrt(dx*dx+dy*dy+1e-6)
			}
			w := math.Abs(1.17 - math.Pow(max(sum/5, 0), 1.4))
			w *= w
			v[r*cols+k] = clip01(w * w * w * 1.5)
		}
	}
}

func plasma(v []float64, rows, cols int, c Ctx) {
	aspect, t := float64(cols)/float64(rows), c.T
	xs, ys := line(0, aspect, cols), line(0, 1, rows)
	for r := range rows {
		y := ys[r] * 3 / c.Scale
		s2 := math.Sin(y*3 - t*1.3)
		for k := range cols {
			x := xs[k] * 3 / c.Scale
			w := math.Sin(x*2+t) + s2 + math.Sin((x+y)*1.5+t*0.7) + math.Sin(math.Sqrt(sq(x-aspect)+sq(y-1.5))*3-t*1.6)
			v[r*cols+k] = 0.5 + 0.5*math.Sin(w*math.Pi/2)
		}
	}
}

// stripes is soft bars sliding sideways, leaning by an angle in degrees.
func stripes(angle float64) plainPattern {
	sin, cos := math.Sincos(angle * math.Pi / 180)
	return func(v []float64, rows, cols int, c Ctx) {
		xs, ys := line(0, float64(cols)/float64(rows), cols), line(0, 1, rows)
		for r, y := range ys {
			for k, x := range xs {
				v[r*cols+k] = smoothstep(0.35, 0.65, 0.5+0.5*math.Sin(tau*((x*cos+y*sin)*1.2/c.Scale-c.T*0.4)))
			}
		}
	}
}

// round fills the picture from each point's distance and angle around the middle.
func round(v []float64, rows, cols int, f func(x, y, d float64) float64) {
	xs, ys := centred(rows, cols)
	for r, y := range ys {
		for k, x := range xs {
			v[r*cols+k] = f(x, y, math.Sqrt(x*x+y*y))
		}
	}
}

// ripples is rings spreading from the centre.
func ripples(v []float64, rows, cols int, c Ctx) {
	round(v, rows, cols, func(_, _, d float64) float64 {
		return smoothstep(0.3, 0.7, 0.5+0.5*math.Sin(tau*(d*2.5/c.Scale-c.T*0.6)))
	})
}

// spiral is arms turning around the centre.
func spiral(v []float64, rows, cols int, c Ctx) {
	round(v, rows, cols, func(x, y, d float64) float64 {
		return smoothstep(0.35, 0.75, 0.5+0.5*math.Sin(math.Atan2(y, x)*3+d*14/c.Scale-c.T*2))
	})
}

// tunnel is rings rushing out of the centre, like flying down a tunnel.
func tunnel(v []float64, rows, cols int, c Ctx) {
	round(v, rows, cols, func(_, _, d float64) float64 {
		d += 0.05
		return smoothstep(0.4, 0.8, 0.5+0.5*math.Sin(tau*(0.35/(d*c.Scale)+c.T*0.6))) * clip01(d*3)
	})
}

// radarSweep is a beam turning around the centre with a fading trail.
func radarSweep(v []float64, rows, cols int, c Ctx) {
	round(v, rows, cols, func(x, y, _ float64) float64 {
		if c.T < 0 { // backwards: the other way round, with the trail still behind the beam
			y = -y
		}
		return math.Exp(-mod(math.Atan2(y, x)-math.Abs(c.T)*1.6, tau) / (0.9 * c.Scale))
	})
}

// diamonds is diamond shapes growing out of the centre.
func diamonds(v []float64, rows, cols int, c Ctx) {
	round(v, rows, cols, func(x, y, _ float64) float64 {
		return smoothstep(0.3, 0.7, 0.5+0.5*math.Sin(tau*((math.Abs(x)+math.Abs(y))*1.8/c.Scale-c.T*0.6)))
	})
}

// kaleidoscope is mirrored shapes folding in and out.
func kaleidoscope(v []float64, rows, cols int, c Ctx) {
	round(v, rows, cols, func(x, y, _ float64) float64 {
		a, b := math.Abs(x)*7/c.Scale, math.Abs(y)*7/c.Scale
		return smoothstep(0.35, 0.8, 0.5+0.5*math.Sin(a+c.T+1.5*math.Sin(b*1.3-c.T*0.7))*math.Cos(b-c.T*0.6))
	})
}

func fill(v []float64, x float64) {
	for i := range v {
		v[i] = x
	}
}

func breathe(v []float64, _, _ int, c Ctx) {
	fill(v, sq(0.5-0.5*math.Cos(c.T*1.2)))
}

// heartbeat thumps twice, rests, thumps twice (about 72 beats a minute at speed 1).
func heartbeat(v []float64, _, _ int, c Ctx) {
	ph := mod(c.T*1.2, 1)
	fill(v, 0.08+0.92*min(1, bell(ph-0.05, 0.045)+0.7*bell(ph-0.27, 0.05)))
}

// fire burns from both ends of a wide zone, meeting in the middle (the array: from the bar end and the stage end). On
// a wall it burns upward; a single row just flickers.
type fire struct{ g1, g2 []float64 }

const fireRows, fireCols = 24, 48

func newFire() Drawer {
	r := rng.New()
	f := &fire{make([]float64, fireRows*fireCols), make([]float64, fireRows*fireCols)}
	for _, g := range [][]float64{f.g1, f.g2} {
		for i := range g {
			g[i] = float64(float32(r.Float64()))
		}
	}
	return f
}

func (f *fire) Clone() Drawer { return f } // it only ever reads its dots

func (f *fire) Draw(v []float64, rows, cols int, c Ctx) {
	if cols > rows && rows > 8 && !c.Upright {
		fromBothEnds(v, rows, cols, func(v []float64, rows, cols int) { f.up(v, rows, cols, c) })
		return
	}
	f.up(v, rows, cols, c)
}

func (f *fire) up(v []float64, rows, cols int, c Ctx) {
	aspect, cy := float64(cols)/float64(max(1, rows)), 3/c.Scale
	fill(v, 0)
	addDots(v, rows, cols, f.g1, cy*aspect, cy, c.T*2.2, 0.65)
	addDots(v, rows, cols, f.g2, cy*aspect*2, cy*2, c.T*4, 0.35)
	ys := line(0, 1, rows) // 0 top, 1 bottom
	for i, n := range v {
		if narrow(rows) {
			v[i] = clip01(0.25 + 0.9*(n-0.3))
		} else {
			v[i] = clip01(n*1.4 + ys[i/cols]*1.25 - 1.05)
		}
	}
}

// addDots adds `part` of a picture of wide x high dots, risen by `rise`, blended smoothly and repeating at the edges.
func addDots(v []float64, rows, cols int, dots []float64, wide, high, rise, part float64) {
	type spot struct {
		at [4]int
		w  [4]float64
	}
	find := func(p float64, n int) spot {
		k := math.Floor(p)
		s := spot{w: img.CubicParts(p - k)}
		for i := range s.at {
			s.at[i] = ((int(k)-1+i)%n + n) % n
		}
		return s
	}
	across := make([]spot, cols)
	for i, x := range line(0, wide, cols) {
		across[i] = find(x, fireCols)
	}
	var row [fireCols]float64
	for r, y := range line(0, high, rows) {
		s := find(mod(y+rise, fireRows), fireRows)
		for k := range row {
			row[k] = 0
			for i, at := range s.at {
				row[k] += dots[at*fireCols+k] * s.w[i]
			}
		}
		for k, a := range across {
			v[r*cols+k] += part * (row[a.at[0]]*a.w[0] + row[a.at[1]]*a.w[1] + row[a.at[2]]*a.w[2] + row[a.at[3]]*a.w[3])
		}
	}
}

// fromBothEnds turns an upward pattern so it rises along the long side from both ends at once. The main array is 12
// rows of 35 on the ceiling with the 35 running bar to stage, so "up" there is along the 35, meeting in the middle.
func fromBothEnds(v []float64, rows, cols int, up func(v []float64, rows, cols int)) {
	half := (cols + 1) / 2
	u := make([]float64, half*rows)
	up(u, half, rows) // its last row is the bottom
	for r := range rows {
		for k := range cols {
			at := half - 1 - k
			if k >= half {
				at = k - half
			}
			v[r*cols+k] = u[at*rows+r]
		}
	}
}

// aurora is soft curtains of light drifting sideways.
func aurora(v []float64, rows, cols int, c Ctx) {
	xs, ys := centred(rows, cols)
	t := c.T * 0.5
	for k, x := range xs {
		u := x / c.Scale
		band := math.Sin(u*3.1+t)*0.6 + math.Sin(u*7.3-t*1.7)*0.3 + math.Sin(u*13+t*2.3)*0.15
		mid := 0.15 * math.Sin(u*2+t*0.8)
		for r, y := range ys {
			v[r*cols+k] = clip01(math.Exp(-sq((y-mid)*3)) * (0.55 + 0.45*band) * 1.2)
		}
	}
}

// lavaLamp is blobs that drift, merge and split.
func lavaLamp(v []float64, rows, cols int, c Ctx) {
	xs, ys := centred(rows, cols)
	aspect := float64(cols) / float64(max(1, rows))
	size := 0.16 * c.Scale
	if narrow(rows) { // a single row of lights needs bigger blobs to show
		size *= 2.2
	}
	var bx, by [6]float64
	for i := range bx {
		n := float64(i)
		bx[i] = 0.42 * aspect * math.Sin(c.T*(0.21+0.07*n)+n*1.7)
		by[i] = 0.38 * math.Sin(c.T*(0.17+0.05*n)+n*2.9)
	}
	for r, y := range ys {
		for k, x := range xs {
			f := 0.0
			for i := range bx {
				f += size * size / (sq(x-bx[i]) + sq(y-by[i]) + 1e-3)
			}
			v[r*cols+k] = smoothstep(0.7, 1.4, f)
		}
	}
}

// checkerboard is squares that swap between light and dark.
func checkerboard(v []float64, rows, cols int, c Ctx) {
	xs, ys := centred(rows, cols)
	size := float32(6 / c.Scale) // 32 bits like the Python app, so a light on an edge falls on the same side
	cell := func(x float64) float64 { return math.Floor(float64((float32(x) + 10) * size)) }
	ph := 0.5 + 0.5*math.Sin(c.T*1.8)
	for r, y := range ys {
		cy := cell(y)
		for k, x := range xs {
			if mod(cell(x)+cy, 2) == 1 {
				v[r*cols+k] = ph
			} else {
				v[r*cols+k] = 1 - ph
			}
		}
	}
}

// across01 fills the picture from places that run 0 to 1 across and down.
func across01(v []float64, rows, cols int, f func(x, y float64) float64) {
	at := func(i, n int) float64 {
		if n == 1 {
			return 0
		}
		return float64(i) / float64(n-1)
	}
	for r := range rows {
		for c := range cols {
			v[r*cols+c] = f(at(c, cols), at(r, rows))
		}
	}
}

func wave(v []float64, rows, cols int, c Ctx)  { ribbons(v, rows, cols, c, 1) }
func weave(v []float64, rows, cols int, c Ctx) { ribbons(v, rows, cols, c, 2) }

// ribbons is one ribbon of light waving up and down, or two crossing over each other.
func ribbons(v []float64, rows, cols int, c Ctx, strands int) {
	across01(v, rows, cols, func(x, y float64) float64 {
		s := math.Sin(tau * (x/c.Scale - c.T*0.3))
		switch {
		case narrow(rows) && strands == 1:
			return 0.5 + 0.5*s
		case narrow(rows):
			return s * s
		case strands == 1:
			return bell(y-0.5-0.36*s, 0.15)
		}
		return max(bell(y-0.5-0.36*s, 0.15), bell(y-0.5+0.36*s, 0.15))
	})
}

// curtain opens from the middle out to the sides, then closes. Never quite shut, so the stage is never dark.
func curtain(v []float64, rows, cols int, c Ctx) {
	open := 0.4 + (0.5-0.5*math.Cos(c.T*0.9))*0.95
	across01(v, rows, cols, func(x, _ float64) float64 {
		return 1 - smoothstep(open-0.35*c.Scale, open, math.Abs(x-0.5)*2)
	})
}

// rise is a band of light climbing from the bottom to the top with a soft tail (along the length on the array).
func rise(v []float64, rows, cols int, c Ctx) {
	at := 1.1 - 1.9*mod(c.T*0.35, 1)
	across01(v, rows, cols, func(x, y float64) float64 {
		d := y
		if narrow(rows) || !c.Upright {
			d = 1 - x
		}
		if d -= at; d >= 0 {
			return math.Exp(-d / (0.22 * c.Scale))
		}
		return bell(d, 0.05)
	})
}

// gradient is a slow, smooth blend drifting across everything. Best with several colours.
func gradient(v []float64, rows, cols int, c Ctx) {
	across01(v, rows, cols, func(x, y float64) float64 {
		u := x * 0.7
		if !narrow(rows) {
			u += y * 0.4
		}
		return math.Abs(2*mod(u/c.Scale-c.T*0.12, 1) - 1)
	})
}

// pendulum is a beam swinging from the top like a spotlight.
func pendulum(v []float64, rows, cols int, c Ctx) {
	swing := math.Sin(c.T * 1.3)
	across01(v, rows, cols, func(x, y float64) float64 {
		if narrow(rows) {
			return bell(x-0.5-0.5*swing, 0.13*c.Scale)
		}
		return bell(math.Atan2((x-0.5)*1.25, y+0.25)-0.75*swing, 0.2*c.Scale)
	})
}
