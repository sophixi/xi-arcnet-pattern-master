package engine

import (
	"math"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

// beamValue is what a held channel sends: its own value, or what the light's look sets on it.
func beamValue(c *config.Channel, look *config.Look) int {
	b := c.Beam
	if b == nil || look == nil {
		return c.Value
	}
	if b.Kind == "wheel" {
		if look.Mode != "solid" && look.Mode != "pattern" && look.Mode != "draw" { // no colour of their own
			return c.Value
		}
		return b.Slots[nearestColour(b.Colors, look.Color)]
	}
	v, ok := look.Beam[b.Kind]
	if !ok {
		return c.Value
	}
	if len(b.Slots) > 0 {
		if i := int(v); i < len(b.Slots) {
			return b.Slots[i]
		}
		return c.Value
	}
	return b.From + int(math.RoundToEven(float64(b.To-b.From)*v))
}

// nearestColour is the slot of a colour wheel closest to a colour, whatever its brightness: the dimmer does that part.
// The same as XI Booking's src/lib/lighting-beam.ts nearestSlot.
func nearestColour(wheel []string, want string) int {
	full := func(hex string) [3]float64 {
		c := toRGB(hex)
		top := max(c[0], c[1], c[2], 1)
		return [3]float64{c[0] / top, c[1] / top, c[2] / top}
	}
	w := full(want)
	best, near := 0, math.Inf(1)
	for i, hex := range wheel {
		c := full(hex)
		if d := (c[0]-w[0])*(c[0]-w[0]) + (c[1]-w[1])*(c[1]-w[1]) + (c[2]-w[2])*(c[2]-w[2]); d < near-1e-9 {
			best, near = i, d
		}
	}
	return best
}
