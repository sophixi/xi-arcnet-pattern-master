package engine

import (
	"math"
	"slices"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

// Dead zones (Sophi, Dec 30: "it's safe to hit the DJ but not the crowd, we need to define dead zones to have no light").
//
// Someone points each moving head at the corners of a place on XI Booking (Room spots). From then on that head's light is
// off whenever its beam could be in there: aimed there, or on the way somewhere else. It's the last thing that happens to
// a zone's channel values, so nothing gets around it: scenes, the Remote, Flash, Test, Autopilot, a song.
//
// The corners become directions in the room, because one place can be reached with several pans and tilts: half a turn
// round and tilted the other way is the same spot. XI Booking's src/lib/lighting-dead.ts does the same maths; both are
// tested with the same points.
//
// What it can't do: heads run by a console, a head somebody re-hung or knocked, a light that ignores its dimmer.

const (
	deadMargin = 4.0  // degrees kept around a zone: the beam's own width, and corners marked by eye
	headHeight = 0.55 // corners are marked on the floor; a beam is also at head height this much nearer to the light
	deadHold   = 0.4  // seconds the beam has to be clear before the light is back: heads answer a little late
	panCells   = 361
	tiltCells  = 181
	// The slowest a head is taken to be, in full ranges a second. Where it is by now is never sent back, so everything
	// between this and "there already" counts as where it may be.
	panPace, tiltPace = 0.2, 0.3
	slowPace          = 0.03 // for one whose move speed channel is held somewhere else than 0
	maxStep           = 0.1  // after a hiccup longer than this, heads get no credit for the rest of it
)

type vec [3]float64

func (a vec) dot(b vec) float64 { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func (a vec) cross(b vec) vec {
	return vec{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

// direction is where a head sends its beam; z is straight down for one that hangs, the middle of its tilt.
func direction(at, turn [2]float64) vec {
	pan, tilt := (at[0]-0.5)*turn[0]*math.Pi/180, (at[1]-0.5)*turn[1]*math.Pi/180
	return vec{math.Sin(tilt) * math.Cos(pan), math.Sin(tilt) * math.Sin(pan), math.Cos(tilt)}
}

// planes are the sides of the cone around a zone's corners, facing in. Their order doesn't matter. Fewer than 3 = no zone.
func planes(corners [][2]float64, turn [2]float64) []vec {
	var out []vec
	for i := range corners {
		for j := range corners {
			n := direction(corners[i], turn).cross(direction(corners[j], turn))
			size := math.Sqrt(n.dot(n))
			if i == j || size < 1e-3 {
				continue
			}
			n = vec{n[0] / size, n[1] / size, n[2] / size}
			most := 0.0
			for _, c := range corners {
				d := n.dot(direction(c, turn))
				if d < -1e-6 {
					most = 0
					break
				}
				most = max(most, d)
			}
			if most > 0.01 {
				out = append(out, n)
			}
		}
	}
	return out
}

// inDead says whether a beam that way is in the zone, on the floor or at head height on its way there.
func inDead(sides []vec, d vec) bool {
	far := 1.0
	if d[2] > 0 {
		far = headHeight
	}
	for s := 1.0; s >= far-1e-9; s -= 0.05 {
		p := vec{d[0] * s, d[1] * s, d[2]}
		least := -math.Sin(deadMargin*math.Pi/180) * math.Sqrt(p.dot(p))
		if !slices.ContainsFunc(sides, func(n vec) bool { return n.dot(p) < least }) {
			return true
		}
	}
	return false
}

// deadMap is a head's dead zones over its whole pan and tilt, kept as sums so any stretch of it is one lookup.
type deadMap struct {
	zones    [][][2]float64
	turn     [2]float64
	unmarked bool // it isn't marked for every zone: nobody knows where it's safe
	sum      []int32
}

func newDeadMap(zones [][][2]float64, turn [2]float64) *deadMap {
	m := &deadMap{zones: zones, turn: turn, sum: make([]int32, (panCells+1)*(tiltCells+1))}
	var all [][]vec
	for _, z := range zones {
		if p := planes(z, turn); len(p) >= 3 {
			all = append(all, p)
		} else {
			m.unmarked = true
		}
	}
	for p := range panCells {
		line := int32(0)
		for t := range tiltCells {
			d := direction([2]float64{float64(p) / (panCells - 1), float64(t) / (tiltCells - 1)}, turn)
			if slices.ContainsFunc(all, func(sides []vec) bool { return inDead(sides, d) }) {
				line++
			}
			m.sum[(p+1)*(tiltCells+1)+t+1] = m.sum[p*(tiltCells+1)+t+1] + line
		}
	}
	return m
}

// hits says whether any place between lo and hi is in a dead zone.
func (m *deadMap) hits(lo, hi [2]float64) bool {
	p0, p1 := int(lo[0]*(panCells-1)), int(math.Ceil(hi[0]*(panCells-1)))+1
	t0, t1 := int(lo[1]*(tiltCells-1)), int(math.Ceil(hi[1]*(tiltCells-1)))+1
	at := func(p, t int) int32 { return m.sum[min(p, panCells)*(tiltCells+1)+min(t, tiltCells)] }
	return at(p1, t1)-at(p0, t1)-at(p1, t0)+at(p0, t0) > 0
}

// headAt is where a head may be right now: it was told to go to `to`, and is somewhere between lo and hi.
type headAt struct {
	zones      *deadMap
	lo, hi, to [2]float64
	clear      float64 // seconds its beam has been out of every dead zone
}

var anywhere = headAt{hi: [2]float64{1, 1}, to: [2]float64{0.5, 0.5}}

// follow moves on by dt and then takes the new place to go to.
func (h *headAt) follow(to [2]float64, pace [2]float64, dt float64) {
	for k := range to {
		step := pace[k] * min(dt, maxStep)
		h.lo[k] = min(max(h.lo[k], min(h.to[k], h.lo[k]+step)), to[k])
		h.hi[k] = max(min(h.hi[k], max(h.to[k], h.hi[k]-step)), to[k])
	}
	h.to = to
}

// degreesOf is how far the zone's heads pan and tilt in all.
func degreesOf(z *config.Zone) [2]float64 {
	turn := [2]float64{540, 270}
	for _, c := range z.Channels {
		switch {
		case c.Job == "pan" && c.Degrees > 0:
			turn[0] = c.Degrees
		case c.Job == "tilt" && c.Degrees > 0:
			turn[1] = c.Degrees
		}
	}
	return turn
}

// keepDark turns off every head whose beam may be in a dead zone, from the very values that are about to be sent.
func (f *frame) keepDark(z *config.Zone, st *zoneState) {
	n := len(z.Channels)
	if len(z.Dead) == 0 || n == 0 {
		st.heads = nil
		return
	}
	turn, pace := degreesOf(z), [2]float64{panPace, tiltPace}
	for _, c := range z.Channels {
		if c.Job == "speed" && c.Value != 0 {
			pace = [2]float64{slowPace, slowPace}
		}
	}
	// after a while of not being told where to go by us, a head can be anywhere
	if len(st.heads) != z.Lights() || st.headsTick != f.ticks-1 || f.HandedOver || f.Away[z.IP] {
		old := st.heads
		st.heads = make([]headAt, z.Lights())
		for l := range st.heads {
			st.heads[l] = anywhere
			if l < len(old) {
				st.heads[l].zones = old[l].zones
			}
		}
	}
	st.headsTick = f.ticks
	aim := f.Aim
	if aim != nil && (aim.Zone != z.ID || f.Clock() >= aim.Until) {
		aim = nil
	}
	drawn := false
	for l := range st.heads {
		h, enc := &st.heads[l], st.enc[l*n:(l+1)*n]
		var zones [][][2]float64
		if l < len(z.Dead) {
			zones = z.Dead[l]
		}
		same := func(a, b [][2]float64) bool { return slices.Equal(a, b) }
		old := h.zones == nil || h.zones.turn != turn || !slices.EqualFunc(h.zones.zones, zones, same)
		if old && !drawn { // one a frame: a map takes long enough to make every light stutter
			h.zones = newDeadMap(zones, turn)
			h.zones.unmarked = h.zones.unmarked || l >= len(z.Dead)
			old, drawn = false, true
		}
		var to [2]float64
		if !f.Blackout { // a blackout is every channel at 0, so heads go to 0 as well
			to = headed(z.Channels, enc)
		}
		h.follow(to, pace, f.real)
		if old || h.zones.hits(h.lo, h.hi) {
			h.clear = 0
		} else {
			h.clear += min(f.real, maxStep)
		}
		mine := aim != nil && (aim.Light < 0 || aim.Light == l)
		if mine && aim.Mark { // someone is pointing it at a zone's corners and has to see it
			continue
		}
		if h.clear >= deadHold && (!h.zones.unmarked || mine || f.testing(z)) {
			continue
		}
		lightsOut(z.Channels, enc)
	}
}

// headed is the pan and tilt in a light's channel values.
func headed(channels []config.Channel, enc []uint8) (at [2]float64) {
	fine := [2]float64{}
	has := [2]bool{}
	for i, c := range channels {
		v := float64(enc[i])
		switch c.Job {
		case "pan":
			at[0] = v
		case "tilt":
			at[1] = v
		case "panFine":
			fine[0], has[0] = v, true
		case "tiltFine":
			fine[1], has[1] = v, true
		}
	}
	for k := range at {
		if has[k] {
			at[k] = (at[k]*256 + fine[k]) / 65535
		} else {
			at[k] /= 255
		}
	}
	return at
}

// lightsOut takes everything that makes light to 0. The head keeps moving, and its wheels stay where they are.
func lightsOut(channels []config.Channel, enc []uint8) {
	source := false
	for i, c := range channels {
		switch c.Job {
		case "dimmer", "red", "green", "blue", "white", "amber", "uv", "lime":
			enc[i], source = 0, true
		}
	}
	if source {
		return
	}
	for i, c := range channels { // no dimmer and no colours: the shutter is all there is
		if c.Job == "shutter" {
			enc[i] = 0
		}
	}
}
