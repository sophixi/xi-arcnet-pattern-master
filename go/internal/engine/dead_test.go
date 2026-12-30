package engine

import (
	"math"
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

var usual = [2]float64{540, 270}

// at is the pan and tilt for a place on the floor, x and y as many times the head's height away from under it.
func at(x, y float64) [2]float64 {
	return [2]float64{0.5 + math.Atan2(y, x)*180/math.Pi/540, 0.5 + math.Atan(math.Hypot(x, y))*180/math.Pi/270}
}

// XI Booking's lighting-dead.test.ts has the same zone and the same places.
var crowd = [][2]float64{{0.6, 0.65}, {0.4, 0.65}, {0.4, 0.75}, {0.6, 0.75}}

func TestDeadPlaces(t *testing.T) {
	sides := planes(crowd, usual)
	for _, c := range []struct {
		at   [2]float64
		dead bool
	}{
		{[2]float64{0.5, 0.7}, true}, {[2]float64{0.5, 0.5}, false}, {[2]float64{0.5, 0.3}, false}, {[2]float64{0.62, 0.7}, false},
		{[2]float64{0.5 + 1.0/3, 0.3}, true}, {[2]float64{0.5 - 1.0/3, 0.3}, true}, // half a turn round, tilted the other way
		{[2]float64{0.5, 0.745}, true}, {[2]float64{0.5, 0.9}, false}, {[2]float64{0.5, 0}, false},
	} {
		if got := inDead(sides, direction(c.at, usual)); got != c.dead {
			t.Errorf("%v: %v", c.at, got)
		}
	}
	if len(planes([][2]float64{{0.4, 0.6}, {0.4, 0.7}, {0.4, 0.8}}, usual)) >= 3 || len(planes([][2]float64{{0.4, 0.6}, {0.4, 0.6}, {0.4, 0.6}, {0.4, 0.6}}, usual)) >= 3 {
		t.Error("corners in a line aren't a zone")
	}
	// a crowd right under the head, corners in any order: every way to point straight down is dead
	under := planes([][2]float64{at(1, 1), at(-1, -1), at(-1, 1), at(1, -1)}, usual)
	for pan := 0.0; pan <= 1; pan += 0.05 {
		if !inDead(under, direction([2]float64{pan, 0.5}, usual)) || !inDead(under, direction([2]float64{pan, 0.6}, usual)) {
			t.Error("under the head with pan", pan)
		}
		if inDead(under, direction([2]float64{pan, 0.95}, usual)) {
			t.Error("up in the air with pan", pan)
		}
	}
	// just past the crowd on the floor, but through people's heads on the way there
	if !inDead(under, direction(at(1.5, 0), usual)) || inDead(under, direction(at(2.2, 0), usual)) {
		t.Error("head height")
	}
}

// The map must never call a place safe that the maths doesn't.
func TestDeadMap(t *testing.T) {
	m := newDeadMap([][][2]float64{crowd}, usual)
	sides := planes(crowd, usual)
	if m.unmarked || !m.hits([2]float64{0, 0}, [2]float64{1, 1}) || !m.hits([2]float64{0.5, 0.5}, [2]float64{0.5, 1}) {
		t.Error("whole range")
	}
	missed := 0
	for p := 0.0; p <= 1; p += 0.0031 {
		for q := 0.0; q <= 1; q += 0.0037 {
			a := [2]float64{p, q}
			if inDead(sides, direction(a, usual)) && !m.hits(a, a) {
				missed++
			}
		}
	}
	if missed > 0 {
		t.Error("places missed:", missed)
	}
	if !newDeadMap([][][2]float64{crowd, {}}, usual).unmarked {
		t.Error("a zone without corners")
	}
}

// deadMovers is the three movers with the crowd marked for the first two.
func deadMovers(t *testing.T) (*Engine, *config.Zone, func(look map[string]any, seconds float64) [][]uint8) {
	e, z, show := movers(t)
	z.Dead = [][][][2]float64{{crowd}, {crowd}}
	z.Spots = map[string][][2]float64{"Parked": {{0.5, 0.5}}, "DJ": {{0.5, 0.3}}, "Crowd": {{0.5, 0.7}}, "Back": {{0.5, 0.95}}}
	return e, z, func(look map[string]any, seconds float64) [][]uint8 {
		l := show(look)
		for s := 0.05; s < seconds; s += 0.05 {
			l = show(nil)
		}
		return l
	}
}

func look(aim string) map[string]any {
	return map[string]any{"mode": "solid", "color": "#ffffff", "aim": aim}
}

func TestDeadZones(t *testing.T) {
	const dimmer = 3
	e, z, show := deadMovers(t)
	lit := func(what string, l [][]uint8, want ...bool) {
		t.Helper()
		for i, w := range want {
			if got := l[i][dimmer] > 0; got != w {
				t.Errorf("%s: mover %d lit %v", what, i+1, got)
			}
		}
	}
	lit("just started: nobody knows where the heads are", show(look("DJ"), 1), false, false, false)
	lit("on the DJ, the third isn't marked", show(nil, 6), true, true, false)
	l := show(look("Crowd"), 0.05)
	lit("the moment it's sent to the crowd", l, false, false, false)
	if l[0][1] == 0 || l[0][2] != 255 {
		t.Error("it should still move, shutter open:", l[0])
	}
	lit("and while it stays there", show(nil, 10), false, false)
	lit("on the way back", show(look("DJ"), 0.5), false, false)
	lit("there", show(nil, 6), true, true)
	// over the crowd to the back wall: dark on the way, though both ends are safe
	lit("starting across", show(look("Back"), 0.05), false, false)
	lit("across", show(nil, 6), true, true)
	show(look("DJ"), 6)

	hand := look("DJ")
	hand["pos"] = map[string]any{"0": []any{0.5, 0.7}}
	lit("one dragged there on the Remote", show(hand, 6), false, true)
	hand["pos"] = map[string]any{"0": []any{0.5 + 1.0/3, 0.3}}
	lit("the same place, reached the other way round", show(hand, 8), false, true)
	show(look("Crowd"), 6)
	e.Flash = &Flash{Zones: map[string][]int{"gm": nil}, Until: e.Mono() + 600}
	lit("Flash", show(nil, 1), false, false, false)
	e.Flash = nil
	pilot := look("DJ|Crowd")
	pilot["sweep"] = 3.0
	lit("split", show(pilot, 8), true, false)

	// Test shows a head nobody marked yet, but not into a zone that is
	show(look("Crowd"), 6)
	e.Test = &Test{Zone: "gm", Start: e.Clock() - 100, Until: e.Clock() + 600}
	lit("Test", show(nil, 1), false, false, true)
	light, channel := 0, dimmer
	e.Test.Light, e.Test.Channel = &light, &channel
	show(nil, 6)
	lit("one channel at a time: pan and tilt are at 0, up in the air", show(nil, 1), true, false, false)
	e.Test = nil

	// the aim pad: lit where it's safe, everywhere while marking
	e.Aim = &Aim{Zone: "gm", Light: 0, Pan: 0.5, Tilt: 0.7, Until: e.Clock() + 600, Solo: true}
	lit("aiming a spot in the crowd", show(nil, 6), false, false, false)
	e.Aim.Mark = true
	lit("marking the crowd", show(nil, 0.05), true, false, false)
	e.Aim = &Aim{Zone: "gm", Light: 2, Pan: 0.5, Tilt: 0.7, Until: e.Clock() + 600, Solo: true}
	lit("aiming one that isn't marked", show(nil, 6), false, false, true)
	e.Aim = nil

	// heads go to 0 in a blackout and come back past the crowd
	z.Dead = append(z.Dead, [][][2]float64{crowd})
	lit("all marked", show(look("Back"), 8), true, true, true)
	e.Blackout = true
	show(nil, 8)
	e.Blackout = false
	lit("after a blackout", show(nil, 0.05), false, false, false)
	lit("a while later", show(nil, 6), true, true, true)
	e.HandedOver = true
	show(nil, 1)
	e.HandedOver = false
	lit("back from a console", show(nil, 1), false, false, false)
	lit("settled", show(nil, 6), true, true, true)

	z.Channels[7].Job, z.Channels[7].Value = "speed", 200
	show(look("DJ"), 6)
	lit("a slow head takes longer", show(nil, 1), false)
	z.Dead = nil
	lit("no dead zones", show(look("Crowd"), 0.05), true, true, true)
}

func TestDarkWithoutADimmer(t *testing.T) {
	ch := func(jobs ...string) (out []config.Channel) {
		for _, j := range jobs {
			out = append(out, config.Channel{Job: j})
		}
		return out
	}
	enc := []uint8{9, 9, 9, 9, 9, 9}
	lightsOut(ch("pan", "shutter", "red", "white", "uv", "fixed"), enc)
	same(t, "colours", enc, 9, 9, 0, 0, 0, 9)
	enc = []uint8{9, 9, 9}
	lightsOut(ch("pan", "shutter", "fixed"), enc)
	same(t, "only a shutter", enc, 9, 0, 9)
}

func BenchmarkDeadMap(b *testing.B) {
	for b.Loop() {
		newDeadMap([][][2]float64{crowd, crowd}, usual)
	}
}
