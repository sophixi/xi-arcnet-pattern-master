package patterns

import "math"

// Seeded is a pattern that remembers nothing, for song light shows: a player can jump anywhere in a song, so everything
// has to come from the clock alone. Only the ones built on what came before need another version; the flashes come from
// Hash01, the same as in XI Booking's preview, so the same moment of a song always looks the same.
func (k *Kind) Seeded() Drawer {
	switch k.Name {
	case "Sparkle":
		return plainPattern(seededSparkle)
	case "Static":
		return plainPattern(seededStatic)
	case "Lightning":
		return plainPattern(seededLightning)
	}
	if k.New == nil {
		return nil // made for the wall: nothing to remember
	}
	return k.New()
}

// seededSparkle flashes each light at its own moments.
func seededSparkle(v []float64, rows, cols int, c Ctx) {
	each(v, rows, cols, func(r, k float64) float64 {
		period := c.Scale / 0.35 * (0.6 + Hash01(r, k)*0.8)
		return math.Exp(-mod(c.T+Hash01(k, r)*50, period) * 3)
	})
}

func seededStatic(v []float64, rows, cols int, c Ctx) {
	n := math.Floor(c.T * 12)
	each(v, rows, cols, func(r, k float64) float64 { return sq(Hash01(r*97+n, k*13+n)) })
}

// seededLightning has one flash in every 3 seconds, over some of the columns.
func seededLightning(v []float64, rows, cols int, c Ctx) {
	fill(v, 0)
	slot := math.Floor(c.T / 3)
	dt := c.T - slot*3 - Hash01(slot, 1)*2.2
	if dt < 0 || dt >= 0.6 {
		return
	}
	flick := 1.0
	if dt >= 0.06 && (dt <= 0.14 || dt >= 0.2) {
		flick = math.Exp(-(dt-0.2)*6) * 0.5
	}
	wide := max(1, math.Floor(float64(cols)*(0.25+0.5*Hash01(slot, 2))*c.Scale))
	from := math.Floor(Hash01(slot, 3) * max(1, float64(cols)-wide+1))
	each(v, rows, cols, func(_, k float64) float64 {
		if k >= from && k < from+wide {
			return flick
		}
		return flick * 0.15
	})
}
