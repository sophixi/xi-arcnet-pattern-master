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
	at := func(span []int, v float64) int { return span[0] + int(math.RoundToEven(float64(span[1]-span[0])*v)) }
	if v := look.Beam["scroll"]; b.Kind == "gobo" && v > 0 && b.Scroll != nil {
		return at(b.Scroll, v)
	}
	v, ok := look.Beam[b.Kind]
	if !ok {
		return c.Value
	}
	if len(b.Slots) > 0 {
		if i := int(v); i < len(b.Slots) {
			if s := look.Beam["shake"]; b.Kind == "gobo" && s > 0 && i < len(b.Shake) && b.Shake[i] != nil {
				return at(b.Shake[i], s)
			}
			return b.Slots[i]
		}
		return c.Value
	}
	if b.Kind == "spin" && b.Back != nil && look.Beam["spinBack"] > 0 {
		return at(b.Back, v)
	}
	return at([]int{b.From, b.To}, v)
}

// nearestColour is the slot of a colour wheel closest to a colour, whatever its brightness (the dimmer does that part):
// the hue first, less so the paler either one is, then how pale it is. The same as XI Booking's src/lib/lighting-beam.ts
// nearestSlot.
func nearestColour(wheel []string, want string) int {
	// the colour without its white, and how much white that was
	split := func(hex string) (hue [3]float64, pale float64) {
		c := toRGB(hex)
		top, low := max(c[0], c[1], c[2]), min(c[0], c[1], c[2])
		if top <= low {
			return [3]float64{1, 1, 1}, 1
		}
		for i, v := range c {
			hue[i] = (v - low) / (top - low)
		}
		return hue, low / top
	}
	w, wp := split(want)
	best, near := 0, math.Inf(1)
	for i, hex := range wheel {
		s, sp := split(hex)
		d := (1-wp)*(1-sp)*((s[0]-w[0])*(s[0]-w[0])+(s[1]-w[1])*(s[1]-w[1])+(s[2]-w[2])*(s[2]-w[2])) + (sp-wp)*(sp-wp)
		if d < near-1e-9 {
			best, near = i, d
		}
	}
	return best
}
