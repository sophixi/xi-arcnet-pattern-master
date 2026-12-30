package engine

import (
	"math"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/img"
)

// light is a zone's colours, 0 to 255 with everything in between. The dimmers work on this, so what they take away is
// rounded once, when it becomes channel values. In whole numbers a light at 20% had 8 steps left to fade with.
type light struct {
	W, H int
	Pix  []float32 // red, green, blue of each pixel, row by row
}

func newLight(w, h int) *light { return &light{w, h, make([]float32, w*h*3)} }

func lightOf(g *img.Image) *light {
	l := newLight(g.W, g.H)
	for i, v := range g.Pix {
		l.Pix[i] = float32(v)
	}
	return l
}

// image is the same in whole numbers.
func (l *light) image() *img.Image {
	g := img.New(l.W, l.H, 3)
	for i, v := range l.Pix {
		g.Pix[i] = uint8(v + 0.5)
	}
	return g
}

func dimAll(pix []float32, level float64) {
	for i := range pix {
		pix[i] *= float32(level)
	}
}

func dim(l *light, level float64) {
	if level < 1 {
		dimAll(l.Pix, level)
	}
}

// mix fades a picture in over an older one: k 0 is all the old, 1 all the new.
func mix(to, from *light, k float64) {
	for i, v := range to.Pix {
		to.Pix[i] = from.Pix[i] + (v-from.Pix[i])*float32(k)
	}
}

// whole cuts to whole numbers after every step, as the Python app does (tests).
func (e *Engine) whole(l *light, add float32) *light {
	if e.AsPython {
		for i, v := range l.Pix {
			l.Pix[i] = float32(uint8(v + add))
		}
	}
	return l
}

// curve is the lights' output curve, 0 to 1 for 0 to 255: 0 stays 0, 255 becomes 1.
type curve [256*curveFine + 2]float32

const curveFine = 16 // points for each whole number, straight lines between them

func newCurve(gamma float64) *curve {
	c := new(curve)
	for i := range c {
		c[i] = float32(math.Pow(min(float64(i)/(255*curveFine), 1), gamma))
	}
	return c
}

func (c *curve) at(v float32) float32 {
	x := min(max(v, 0), 255) * curveFine
	i := int(x)
	return c[i] + (c[i+1]-c[i])*(x-float32(i))
}

// channel is a share of full, 0 to 1, as a channel's value.
func channel(v float32) uint8 { return uint8(min(max(v, 0), 1)*255 + 0.5) }

// splitDimmer shares brightness m, 0 to 1, between a light's dimmer channel and its colours: the value for the dimmer,
// and what to multiply the colours by. Both go down together, by the square root. Two channels at 43 of 255 can be set
// far more finely than one at 7, which is the same light. The colours make up for the dimmer's rounding.
func splitDimmer(m float32) (dimmer uint8, colours float32) {
	if m <= 0 {
		return 0, 1
	}
	d := math.Ceil(math.Sqrt(float64(min(m, 1))) * 255)
	return uint8(d), float32(255 / d)
}
