package config

import "slices"

// MotionKinds are the ways heads can move around where they point, by name (the same list as XI Booking's
// src/lib/lighting-motion.ts; the shapes are in internal/engine/motion.go).
var MotionKinds = []string{
	"circle", "oval", "eight", "tall", "side", "updown", "diagonal", "cross", "square", "triangle", "diamond", "star",
	"flower", "clover", "crown", "spiral", "heart", "bounce", "wave", "zigzag", "pendulum", "wander", "jump", "fan", "lift",
	"scissors", "step", "snap", "flyout", "nod",
}

// Motion is how moving heads keep moving around where the look points them.
type Motion struct {
	Kind    string  `json:"kind"`
	Size    float64 `json:"size"`   // 0-1: 1 is 60 degrees of pan and 45 of tilt each way
	Speed   float64 `json:"speed"`  // 1 = once in 4 s at 120 BPM
	Spread  float64 `json:"spread"` // how far apart the heads run: 0 together, 1 evenly over the whole shape
	Mirror  bool    `json:"mirror,omitempty"`
	Reverse bool    `json:"reverse,omitempty"`
}

func readMotion(v any) *Motion {
	f := asFields(v)
	kind := text(f["kind"])
	if !slices.Contains(MotionKinds, kind) {
		return nil
	}
	of := func(key string, def, low, high float64) float64 {
		if n, ok := number(f[key]); ok {
			return clamp(n, low, high)
		}
		return def
	}
	m := &Motion{Kind: kind, Size: of("size", 0.4, 0.05, 1), Speed: of("speed", 1, 0, 4), Spread: of("spread", 0, 0, 1)}
	m.Mirror, _ = f["mirror"].(bool)
	m.Reverse, _ = f["reverse"].(bool)
	return m
}

// Moves is a look with a motion, its own or a single light's.
func (l *Look) Moves() bool {
	return l.Motion != nil || slices.ContainsFunc(l.Picks, func(p Pick) bool { return p.Look.Motion != nil })
}
