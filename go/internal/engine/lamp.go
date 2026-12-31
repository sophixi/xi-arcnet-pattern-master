package engine

import "github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"

// Lamp turns the lamps of a zone's lights on or off, for lights with a lamp behind a shutter: a light that's only dark
// still burns its lamp. The light wants the value held for 3 seconds. One light after another, or every ballast would
// pull its starting current at once.
type Lamp struct {
	On    bool
	Start float64 // on Mono
}

const (
	lampHold = 5.0
	lampStep = 1.0
)

// lamps puts the lamp command into a zone's channel values while it runs, whatever else is playing. It says whether it did.
func (e *Engine) lamps(z *config.Zone, enc []uint8) bool {
	cmd, ok := e.Lamps[z.ID]
	n := len(z.Channels)
	if !ok || n == 0 {
		return false
	}
	at, some := e.Mono()-cmd.Start, false
	for i, c := range z.Channels {
		if c.Lamp == nil {
			continue
		}
		v := c.Lamp.Off
		if cmd.On {
			v = c.Lamp.On
		}
		for l := range len(enc) / n {
			if t := at - float64(l)*lampStep; t >= 0 && t < lampHold {
				enc[l*n+i], some = uint8(v), true
			}
		}
	}
	return some
}
