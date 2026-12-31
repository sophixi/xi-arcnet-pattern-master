package patterns

import "math"

// Wall says where every light hangs, for the patterns made for the stage's two rows of bars at different heights.
type Wall struct {
	A    []float64 // 0-1 across the wall (the same for a whole bar)
	D    []float64 // 0 in the middle, 1 at both sides
	Y    []float64 // 0-1 down the wall, the real height
	P    []float64 // 0-1 down its own bar
	K    []float64 // which column of bars
	Low  []float64 // 1 in the bottom row of bars, 0 in the top one
	N    float64   // columns of bars
	Flip bool      // upside down or the other way: Y and P are turned already, patterns that go round read this
}

// wallRun is a light with a tail that comes round again when u passes 1; the next one fades in.
func wallRun(u, tail float64) float64 { return max(math.Exp(-u/tail), bell(1-u, 0.05)) }

// chevron is V shapes running down the wall, the point in the middle.
func chevron(t, scale float64, w *Wall, i int) float64 {
	return wallRun(mod(t*0.45-w.Y[i]+0.35*(1-w.D[i]), 1), 0.2*scale)
}

// centerOut lights whole bars from the middle out to the sides, or from the sides in.
func centerOut(t, scale float64, w *Wall, i int) float64 {
	d := w.D[i]
	if w.Flip {
		d = 1 - d
	}
	return wallRun(mod(t*0.5-0.7*d, 1), 0.22*scale)
}

// callAndAnswer: the top row hits twice, then the bottom row answers.
func callAndAnswer(t, scale float64, w *Wall, i int) float64 {
	u := mod(t*0.25-0.5*w.Low[i], 1)
	if u < 0.5 {
		hit := mod(u, 0.25)
		return smoothstep(0, 0.02, hit) * math.Exp(-hit/(0.09*scale))
	}
	return math.Exp(-(u - 0.25) / (0.09 * scale))
}

// pour runs light down a top bar and drops it into the one below, each column at its own moment.
func pour(t, scale float64, w *Wall, i int) float64 {
	tail := 0.15 * scale
	at := mod(t*0.32+Hash01(w.K[i], 1), 1)*(1.15+3*tail) - 0.08 - w.Y[i]
	if at >= 0 {
		return math.Exp(-at / tail)
	}
	return bell(at, 0.03)
}

// carousel is two lights chasing each other round the wall, along the top row and back along the bottom.
func carousel(t, scale float64, w *Wall, i int) float64 {
	at := w.K[i]
	if w.Low[i] == 1 {
		at = 2*w.N - 1 - at
	}
	at /= 2 * w.N
	if !w.Flip {
		at = -at
	}
	return wallRun(mod(t*0.4+2*at, 1), 0.2*scale)
}

// build fills the whole wall from the bottom over 8 seconds, then drops: for the build before a drop.
func build(t, scale float64, w *Wall, i int) float64 {
	level := mod(t/8, 1)
	behind := level*1.2 - (0.75*(1-w.Y[i]) + 0.25*w.D[i])
	lit := smoothstep(0, 0.06, behind) * (0.45 + 0.55*math.Exp(-max(behind, 0)/(0.2*scale)))
	return max(lit, smoothstep(0.84, 0.94, level)) * (1 - smoothstep(0.97, 1, level))
}

// scissors is two beams across the wall, crossing in the middle, opening and closing.
func scissors(t, scale float64, w *Wall, i int) float64 {
	lean := math.Cos(t*0.7) * (w.A[i] - 0.5)
	return bell(min(math.Abs(w.Y[i]-0.5-lean), math.Abs(w.Y[i]-0.5+lean)), 0.13*scale)
}

// pinch brings light in from the top and the bottom; it meets between the two rows and goes back out.
func pinch(t, scale float64, w *Wall, i int) float64 {
	return bell(math.Abs(2*w.Y[i]-1)-math.Abs(2*mod(t*0.3-0.12*w.D[i], 1)-1), 0.24*scale)
}

// wings is a band of light that flaps: the sides go up as the middle goes down.
func wings(t, scale float64, w *Wall, i int) float64 {
	return bell(w.Y[i]-(0.5+0.42*math.Sin(t*1.1)*(1-2*w.D[i])), 0.2*scale)
}

// candles glows every bar from the bottom, slowly rising and sinking. Never dark: a steady look for bands.
func candles(t, scale float64, w *Wall, i int) float64 {
	h := tau * Hash01(w.K[i]*2+w.Low[i], 5)
	level := (0.5 + 0.16*math.Sin(t*0.6+h) + 0.08*math.Sin(t*1.7+2.3*h)) * scale
	return 0.08 + 0.92*(1-smoothstep(level-0.35, level+0.1, 1-w.P[i]))
}

// pillars moves slow light between the middle bars and the outside ones. Never dark: a steady look for bands.
func pillars(t, scale float64, w *Wall, i int) float64 {
	return 0.2 + 0.8*sq(0.5+0.5*math.Cos(tau*(t*0.12-w.D[i]*0.5/scale)))
}

// stabs hits bars picked at random hard and fades them (flashes on purpose).
func stabs(t, scale float64, w *Wall, i int) float64 {
	at := t * 2.2
	k := math.Floor(at)
	if Hash01(w.K[i]*2+w.Low[i], k+40) >= 0.4 {
		return 0
	}
	return math.Exp(-(at - k) / (0.25 * scale))
}
