// Package img holds the few picture operations the lights need. The Python app uses OpenCV for them; these give the
// same results (the engine's tests compare them), without needing anything installed next to the program.
package img

import (
	"math"
	"sync"
)

// Image is 8-bit, C channels a pixel: 1 for grey, 3 for red, green, blue.
type Image struct {
	W, H, C int
	Pix     []uint8
}

func New(w, h, c int) *Image { return &Image{w, h, c, make([]uint8, w*h*c)} }

// Mode is how a picture is resized.
type Mode int

const (
	Area    Mode = iota // the average of what each new pixel covers
	Linear              // smooth blend between neighbours
	Cubic               // smoother blend over four neighbours
	Nearest             // hard steps, so every bulb keeps a crisp value
)

// weights says which source pixels make each new pixel along one side, and how much of each.
type weights struct {
	start []int // for new pixel i: from start[i] to start[i+1] in the lists below
	from  []int
	part  []float64
}

type tableKey struct {
	mode     Mode
	src, dst int
	grows    bool
}

var tables sync.Map // tableKey -> *weights

func (w *weights) add(from int, part float64) {
	w.from, w.part = append(w.from, from), append(w.part, part)
}

func tableFor(mode Mode, src, dst int, grows bool) *weights {
	key := tableKey{mode, src, dst, grows}
	if t, ok := tables.Load(key); ok {
		return t.(*weights)
	}
	t := makeTable(key)
	tables.Store(key, t)
	return t
}

func makeTable(k tableKey) *weights {
	t := &weights{start: make([]int, 1, k.dst+1)}
	scale := float64(k.src) / float64(k.dst)
	last := k.src - 1
	inside := func(i int) int { return min(max(i, 0), last) }
	for d := range k.dst {
		switch {
		case k.src == k.dst:
			t.add(d, 1)
		case k.mode == Nearest:
			t.add(inside(int(math.Floor(float64(d)*scale))), 1)
		case k.mode == Cubic:
			f := (float64(d)+0.5)*scale - 0.5
			at := math.Floor(f)
			for i, c := range CubicParts(f - at) {
				t.add(inside(int(at)-1+i), c)
			}
		case k.mode == Area && !k.grows:
			from, to := float64(d)*scale, float64(d)*scale+scale
			cell := math.Min(scale, float64(k.src)-from)
			hi := min(int(math.Floor(to)), last)
			lo := min(int(math.Ceil(from)), hi)
			if float64(lo)-from > 1e-3 {
				t.add(lo-1, (float64(lo)-from)/cell)
			}
			for s := lo; s < hi; s++ {
				t.add(s, 1/cell)
			}
			if to-float64(hi) > 1e-3 {
				t.add(hi, math.Min(math.Min(to-float64(hi), 1), cell)/cell)
			}
		default:
			f := (float64(d)+0.5)*scale - 0.5
			at := math.Floor(f)
			f -= at
			if k.mode == Area { // made bigger: OpenCV keeps whole pixels and blends only where they meet
				at = math.Floor(float64(d) * scale)
				f = float64(d+1) - (at+1)/scale
				if f <= 0 {
					f = 0
				} else {
					f -= math.Floor(f)
				}
			}
			t.add(inside(int(at)), 1-f)
			t.add(inside(int(at)+1), f)
		}
		t.start = append(t.start, len(t.from))
	}
	return t
}

// CubicParts is how much each of four neighbours counts for a point f of the way from the second to the third.
func CubicParts(f float64) [4]float64 {
	const a = -0.75
	var c [4]float64
	c[0] = ((a*(f+1)-5*a)*(f+1)+8*a)*(f+1) - 4*a
	c[1] = ((a+2)*f-(a+3))*f*f + 1
	c[2] = ((a+2)*(1-f)-(a+3))*(1-f)*(1-f) + 1
	c[3] = 1 - c[0] - c[1] - c[2]
	return c
}

// Resizer keeps its working memory between frames.
type Resizer struct{ rows []float64 }

// Floats resizes a one-channel picture of numbers from sw x sh to dw x dh into dst.
func (z *Resizer) Floats(dst, src []float64, sw, sh, dw, dh int, mode Mode) {
	resize(z, dst, src, sw, sh, 1, dw, dh, mode, func(v float64) float64 { return v })
}

// Image resizes src to dst's size. Both have the same channels.
func (z *Resizer) Image(dst, src *Image, mode Mode) {
	if dst.W == src.W && dst.H == src.H {
		copy(dst.Pix, src.Pix)
		return
	}
	resize(z, dst.Pix, src.Pix, src.W, src.H, src.C, dst.W, dst.H, mode, func(v float64) uint8 {
		return uint8(min(max(math.RoundToEven(v), 0), 255))
	})
}

func resize[T uint8 | float64](z *Resizer, dst, src []T, sw, sh, ch, dw, dh int, mode Mode, out func(float64) T) {
	grows := dw > sw || dh > sh
	tx, ty := tableFor(mode, sw, dw, grows), tableFor(mode, sh, dh, grows)
	line := dw * ch
	if cap(z.rows) < sh*line {
		z.rows = make([]float64, sh*line)
	}
	mid := z.rows[:sh*line]
	for y := range sh {
		in, to := src[y*sw*ch:(y+1)*sw*ch], mid[y*line:(y+1)*line]
		for x := range dw {
			a, b := tx.start[x], tx.start[x+1]
			for c := range ch {
				sum := 0.0
				for i := a; i < b; i++ {
					sum += float64(in[tx.from[i]*ch+c]) * tx.part[i]
				}
				to[x*ch+c] = sum
			}
		}
	}
	for y := range dh {
		a, b := ty.start[y], ty.start[y+1]
		to := dst[y*line : (y+1)*line]
		for x := range to {
			sum := 0.0
			for i := a; i < b; i++ {
				sum += mid[ty.from[i]*line+x] * ty.part[i]
			}
			to[x] = out(sum)
		}
	}
}

// Luma is the brightness of a colour (OpenCV's whole-number sum).
func Luma(r, g, b uint8) uint8 {
	return uint8((uint32(r)*9798 + uint32(g)*19235 + uint32(b)*3735 + 1<<14) >> 15)
}

// Hue is a colour from a hue (0-179, two degrees each), how strong it is and how bright it is.
func Hue(h, s, v uint8) (r, g, b uint8) {
	vf, sf, hf := float64(v)/255, float64(s)/255, float64(h)/30
	at := math.Floor(hf)
	f := hf - at
	p, q, t := vf*(1-sf), vf*(1-sf*f), vf*(1-sf*(1-f))
	c := [6][3]float64{{vf, t, p}, {q, vf, p}, {p, vf, t}, {p, q, vf}, {t, p, vf}, {vf, p, q}}[int(at)%6]
	round := func(x float64) uint8 { return uint8(math.RoundToEven(x * 255)) }
	return round(c[0]), round(c[1]), round(c[2])
}
