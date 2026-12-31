package engine

import (
	"math"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/patterns"
)

const (
	motionCycle = 4.0  // seconds one round takes at speed 1 and 120 BPM: two bars
	motionEase  = 1.0  // seconds from one motion to the next, or to standing still
	motionPan   = 60.0 // degrees each way at full size
	motionTilt  = 45.0
)

// swing is how far off its place a head is now, and the change it's in the middle of.
type swing struct {
	is     config.Motion
	from   [2]float64
	t      float64 // seconds since the change
	offset [2]float64
}

// tempo is how fast motions go: the CDJs' while Beat sync follows them, else the tapped one. Without the push patterns
// get on each beat, which would make heads jerk.
func (e *Engine) tempo() float64 {
	if e.Beat.On && e.Cfg.BeatMotion {
		if heard, bpm, _ := e.Tracker.Heard(); heard && bpm > 0 {
			return bpm / beat.MotionBPM
		}
	}
	return e.pace
}

// swings adds the look's motion to where the heads point. The dead zones look at what is sent, so they cover it.
func (f *frame) swings(z *config.Zone, st *zoneState, look *config.Look, at [][2]float64) {
	n := len(at)
	if len(st.swings) != n {
		st.swings = make([]swing, n)
		for i := range st.swings {
			st.swings[i].t = motionEase
		}
	}
	turn := degreesOf(z)
	aimed := f.testing(z) || f.Aim != nil && f.Aim.Zone == z.ID && f.Clock() < f.Aim.Until
	for i := range at {
		own := look
		if n > 1 {
			for k := range look.Picks {
				for _, l := range look.Picks[k].Lights {
					if l == i {
						own = &look.Picks[k].Look
					}
				}
			}
		}
		var m config.Motion
		if own.Motion != nil && own.Mode != "off" && !aimed {
			m = *own.Motion
		}
		s := &st.swings[i]
		if m != s.is {
			s.is, s.from, s.t = m, s.offset, 0
		}
		s.t += f.dt
		var to [2]float64
		if m.Kind != "" {
			to = motionAt(&m, f.motionClock, i, n)
			to[0] *= m.Size * motionPan / turn[0]
			to[1] *= m.Size * motionTilt / turn[1]
		}
		if aimed { // someone is aiming it: it has to be where they put it
			s.t = motionEase
		}
		k := smooth(min(1, s.t/motionEase))
		s.offset = [2]float64{s.from[0] + (to[0]-s.from[0])*k, s.from[1] + (to[1]-s.from[1])*k}
		at[i] = [2]float64{min(1, max(0, at[i][0]+s.offset[0])), min(1, max(0, at[i][1]+s.offset[1]))}
	}
}

func smooth(k float64) float64 { return k * k * (3 - 2*k) }

// motionAt is where head i of n is on its motion, -1 to 1 across (pan) and up (tilt), after `clock` rounds at speed 1.
// The same as XI Booking's src/lib/lighting-motion.ts: change both, then write the samples again (motion_test.go).
func motionAt(m *config.Motion, clock float64, i, n int) [2]float64 {
	p := clock * m.Speed
	if m.Reverse {
		p = -p
	}
	own := 0 // together, every head makes the same random moves
	if m.Spread > 0 {
		own = i
	}
	side := 1.0 // from the first head to the last, -1 to 1
	if n > 1 {
		side = float64(i)/float64(n-1)*2 - 1
	}
	x, y := motionShape(m.Kind, p-m.Spread*float64(i)/float64(n), own, side, i%2 == 1)
	if m.Mirror && i >= (n+1)/2 {
		x = -x
	}
	return [2]float64{x, y}
}

func frac(v float64) float64 { return v - math.Floor(v) }

// tri goes from -1 to 1 and back in one round, at an even pace.
func tri(p float64) float64 { return 1 - 4*math.Abs(frac(p)-0.5) }

// along is a place on a path of corners, going round once a round.
func along(p float64, corners ...[2]float64) (x, y float64) {
	at := frac(p) * float64(len(corners))
	i := min(int(at), len(corners)-1)
	a, b, k := corners[i], corners[(i+1)%len(corners)], at-float64(i)
	return a[0] + (b[0]-a[0])*k, a[1] + (b[1]-a[1])*k
}

// stops is the same path, but it waits at each corner and goes quickly to the next.
func stops(p float64, corners ...[2]float64) (x, y float64) {
	c := float64(len(corners))
	at := frac(p) * c
	i := math.Floor(at)
	return along((i+smooth(max(0, (at-i-0.75)*4)))/c, corners...)
}

func motionShape(kind string, p float64, own int, side float64, odd bool) (x, y float64) {
	a := 2 * math.Pi * p
	switch kind {
	case "circle":
		return math.Cos(a), math.Sin(a)
	case "oval":
		return math.Cos(a), 0.4 * math.Sin(a)
	case "eight":
		return math.Sin(a), 0.6 * math.Sin(2*a)
	case "tall":
		return 0.6 * math.Sin(2*a), math.Sin(a)
	case "side":
		return math.Sin(a), 0
	case "updown":
		return 0, math.Sin(a)
	case "diagonal":
		return math.Sin(a), math.Sin(a)
	case "cross": // side to side once, then up and down once
		if frac(p) < 0.5 {
			return math.Sin(2 * a), 0
		}
		return 0, math.Sin(2 * a)
	case "square":
		return along(p, [2]float64{-1, -1}, [2]float64{1, -1}, [2]float64{1, 1}, [2]float64{-1, 1})
	case "triangle":
		return along(p, [2]float64{-1, -0.8}, [2]float64{1, -0.8}, [2]float64{0, 1})
	case "diamond":
		return along(p, [2]float64{0, -1}, [2]float64{1, 0}, [2]float64{0, 1}, [2]float64{-1, 0})
	case "star":
		var c [5][2]float64
		for i := range c {
			t := math.Pi/2 + float64(i)*4*math.Pi/5
			c[i] = [2]float64{math.Cos(t), math.Sin(t)}
		}
		return along(p, c[:]...)
	case "flower": // three petals
		r := math.Cos(1.5 * a)
		return r * math.Cos(a/2), r * math.Sin(a/2)
	case "clover": // four
		r := math.Cos(2 * a)
		return r * math.Cos(a), r * math.Sin(a)
	case "crown": // a circle that goes in and out
		r := 0.7 + 0.3*math.Cos(5*a)
		return r * math.Cos(a), r * math.Sin(a)
	case "spiral": // out and back in
		r := (1 - math.Cos(a)) / 2
		return r * math.Cos(3*a), r * math.Sin(3*a)
	case "heart":
		s := math.Sin(a)
		return s * s * s, (13*math.Cos(a) - 5*math.Cos(2*a) - 2*math.Cos(3*a) - math.Cos(4*a) + 2.5) / 14.5
	case "bounce":
		return tri(p), 2*math.Abs(math.Sin(2*a)) - 1
	case "wave":
		return tri(p), 0.4 * math.Sin(4*a)
	case "zigzag":
		return tri(p), 0.5 * tri(4*p)
	case "pendulum":
		s := math.Sin(a)
		return s, s*s - 0.5
	case "wander": // slowly from one random place to the next
		q := 2 * p
		i := math.Floor(q)
		k := smooth(q - i)
		at := func(j float64) (float64, float64) { return randomPlace(j, own) }
		ax, ay := at(i)
		bx, by := at(i + 1)
		return ax + (bx-ax)*k, ay + (by-ay)*k
	case "jump": // a new random place on every other beat
		return randomPlace(math.Floor(4*p), own)
	case "fan": // the heads open to the sides and close
		return side * (1 - math.Cos(a)) / 2, 0
	case "lift": // and one end up, the other down
		return 0, side * math.Sin(a)
	case "scissors": // every other head goes the other way
		if odd {
			return -math.Sin(a), 0
		}
		return math.Sin(a), 0
	case "step":
		return stops(p, [2]float64{-1, -1}, [2]float64{1, -1}, [2]float64{1, 1}, [2]float64{-1, 1})
	case "snap":
		return stops(p, [2]float64{-1, 0}, [2]float64{1, 0})
	case "flyout": // slowly up, quickly back
		q := frac(p)
		if q < 0.75 {
			return 0, 2*smooth(q/0.75) - 1
		}
		return 0, 1 - 2*smooth((q-0.75)*4)
	case "nod": // down on every other beat, easing back up
		q := 1 - frac(4*p)
		return 0, 1 - 2*q*q*smooth(min(1, (1-q)*8))
	}
	return 0, 0
}

func randomPlace(step float64, own int) (x, y float64) {
	return 2*patterns.Hash01(step, float64(own)*2+1) - 1, 2*patterns.Hash01(step, float64(own)*2+2) - 1
}
