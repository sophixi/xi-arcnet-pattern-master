package engine

import (
	"encoding/json"
	"flag"
	"math"
	"os"
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

var writeMotion = flag.String("write-motion", "", "write the samples XI Booking's preview is tested against to this file (its src/lib/lighting-motion-parity.json)")

func moving(m map[string]any) map[string]any {
	return map[string]any{"mode": "solid", "color": "#ffffff", "aim": "DJ", "motion": m}
}

func TestMotionShapes(t *testing.T) {
	type sample struct {
		Motion config.Motion `json:"motion"`
		Clock  float64       `json:"clock"`
		Heads  int           `json:"heads"`
		At     [][2]float64  `json:"at"`
	}
	var samples []sample
	for k, kind := range config.MotionKinds {
		reached := 0.0
		for _, n := range []int{1, 4, 5} {
			m := config.Motion{Kind: kind, Speed: 1, Spread: 1}
			var last [2]float64
			for s := range 4001 {
				at := motionAt(&m, float64(s)/2000, n-1, n)
				if math.Abs(at[0]) > 1.0001 || math.Abs(at[1]) > 1.0001 {
					t.Fatalf("%s goes to %v", kind, at)
				}
				reached = max(reached, math.Abs(at[0]), math.Abs(at[1]))
				// one frame at 40 a second is 0.00625 of a round: no head should be thrown about, except on purpose
				if d := math.Hypot(at[0]-last[0], at[1]-last[1]); s > 0 && kind != "jump" && d > 0.05 {
					t.Fatalf("%s jumps by %.3f at %d", kind, d, s)
				}
				last = at
			}
		}
		if reached < 0.8 {
			t.Errorf("%s hardly moves: %.2f", kind, reached)
		}
		for _, m := range []config.Motion{
			{Kind: kind, Size: 0.4, Speed: 1}, {Kind: kind, Size: 0.4, Speed: 0.5, Spread: 1, Mirror: k%2 == 0, Reverse: k%3 == 0},
		} {
			for _, clock := range []float64{0, 0.13, 0.61, 7.37} {
				s := sample{m, clock, 5, nil}
				for i := range s.Heads {
					at := motionAt(&m, clock, i, s.Heads)
					s.At = append(s.At, [2]float64{math.Round(at[0]*1e4) / 1e4, math.Round(at[1]*1e4) / 1e4})
				}
				samples = append(samples, s)
			}
		}
	}
	if *writeMotion != "" {
		b, err := json.Marshal(samples)
		if err == nil {
			err = os.WriteFile(*writeMotion, append(b, '\n'), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestMotion(t *testing.T) {
	e, z, show := movers(t)
	home := func(i int) [2]float64 { return z.Spots["DJ"][i] }
	off := func(i int) [2]float64 {
		p := e.state(z.ID).facing[i]
		return [2]float64{(p[0] - home(i)[0]) * 540, (p[1] - home(i)[1]) * 270}
	}
	run := func(seconds float64, each func()) {
		for s := 0.0; s < seconds; s += 0.05 {
			show(nil)
			if each != nil {
				each()
			}
		}
	}
	show(map[string]any{"mode": "solid", "aim": "DJ"})
	if e.state(z.ID).swings != nil {
		t.Error("a look without a motion should go the way it always did")
	}
	show(moving(map[string]any{"kind": "circle", "size": 0.5}))
	if o := off(0); math.Hypot(o[0], o[1]) > 2 {
		t.Error("a motion should start gently:", o)
	}
	run(1.2, nil)
	wide, high := 0.0, 0.0
	run(4, func() {
		o := off(0)
		wide, high = max(wide, math.Abs(o[0])), max(high, math.Abs(o[1]))
		if a, b := off(0), off(1); math.Hypot(a[0]-b[0], a[1]-b[1]) > 0.01 {
			t.Fatal("together means together:", a, b)
		}
	})
	if math.Abs(wide-30) > 1 || math.Abs(high-22.5) > 1 {
		t.Errorf("half size: %.1f by %.1f degrees", wide, high)
	}
	// one light on its own motion, the rest standing still
	l := moving(nil)
	l["picks"] = []any{map[string]any{"lights": []any{1.0}, "look": moving(map[string]any{"kind": "side", "size": 1.0})}}
	show(l)
	run(1.2, nil)
	wide = 0
	run(4, func() {
		wide = max(wide, math.Abs(off(1)[0]))
		if o := off(0); math.Hypot(o[0], o[1]) > 0.01 {
			t.Fatal("the first should stand still:", o)
		}
	})
	if wide < 55 {
		t.Error("the second should move:", wide)
	}
	// a tapped tempo sets the pace
	round := func() float64 { b := e.motionClock; run(4, nil); return e.motionClock - b }
	if r := round(); math.Abs(r-1) > 0.03 {
		t.Error("one round in 4 s:", r)
	}
	e.Tracker.Tap(60, e.Tracker.Clock())
	if r := round(); math.Abs(r-0.5) > 0.03 {
		t.Error("half as fast at 60 BPM:", r)
	}
	// aiming one: it goes exactly where it's put
	show(moving(map[string]any{"kind": "circle", "size": 1.0}))
	run(2, nil)
	e.Aim = &Aim{Zone: "gm", Light: 1, Pan: 0.2, Tilt: 0.5, Until: e.Clock() + 60}
	show(nil)
	if at := e.state(z.ID).facing; at[1] != [2]float64{0.2, 0.5} || at[0] != home(0) {
		t.Error("aiming:", at)
	}
	e.Aim = nil
	// turned off, it goes home and stays
	show(map[string]any{"mode": "off", "aim": "DJ", "motion": map[string]any{"kind": "circle"}})
	run(1.5, nil)
	if o := off(2); math.Hypot(o[0], o[1]) > 0.01 {
		t.Error("a head that's off should stand still:", o)
	}
	// never past the end of its range
	z.Spots["DJ"] = [][2]float64{{0, 1}, {1, 0}, {0.5, 0.5}}
	show(moving(map[string]any{"kind": "circle", "size": 1.0}))
	run(5, func() {
		for _, p := range e.state(z.ID).facing {
			if p[0] < 0 || p[0] > 1 || p[1] < 0 || p[1] > 1 {
				t.Fatal("out of range:", p)
			}
		}
	})
	// no saved spots at all: around straight ahead
	z.Spots = nil
	run(1, nil)
	if at := e.state(z.ID).facing; len(at) != 3 || at[0] == at[1] && at[0] == config.DefaultAim {
		t.Error("without spots:", at)
	}
}

// The rule that counts: whatever the motion, a head is dark whenever it's sent into the crowd.
func TestMotionKeepsOutOfTheCrowd(t *testing.T) {
	_, z, show := deadMovers(t)
	z.Spots["Back"] = [][2]float64{{0.5, 0.82}} // right behind them
	sides := planes(crowd, usual)
	channel := func(l []uint8, i int) float64 { return float64(l[i]) / 255 }
	show(look("DJ"), 8)
	var lit, into int
	for _, kind := range config.MotionKinds {
		for _, spread := range []float64{0, 1} {
			m := look("Back")
			m["motion"] = map[string]any{"kind": kind, "size": 1.0, "speed": 0.5, "spread": spread}
			show(m, 0.05)
			for range 200 {
				l := show(nil, 0.05)
				for i := range 2 {
					in := inDead(sides, direction([2]float64{channel(l[i], 0), channel(l[i], 1)}, usual))
					on := l[i][3] > 0
					if in {
						into++
					}
					if on {
						lit++
					}
					if in && on {
						t.Fatalf("%s: mover %d lit in the crowd", kind, i+1)
					}
				}
				if l[2][3] > 0 {
					t.Fatalf("%s: the mover nobody marked is lit", kind)
				}
			}
		}
	}
	if into == 0 || lit == 0 {
		t.Errorf("the test should go into the crowd (%d) and light up outside it (%d)", into, lit)
	}
	t.Logf("in the crowd %d, lit %d of %d", into, lit, len(config.MotionKinds)*2*200*2)
}

func TestBeamExtras(t *testing.T) {
	c := func(m map[string]any) *config.Channel {
		z, err := config.ParseZone(map[string]any{"channels": []any{map[string]any{"job": "fixed", "value": 0.0, "beam": m}}, "cols": 1, "rows": 1, "ip": "2.0.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		return &z.Channels[0]
	}
	gobo := c(map[string]any{"kind": "gobo", "slots": []any{2.0, 7.0, 12.0}, "shake": []any{[]any{}, []any{181.0, 185.0}}, "scroll": []any{132.0, 180.0}})
	spin := c(map[string]any{"kind": "spin", "from": 128.0, "to": 190.0, "back": []any{255.0, 193.0}})
	for _, x := range []struct {
		c    *config.Channel
		beam map[string]any
		want int
	}{
		{gobo, map[string]any{"gobo": 1.0}, 7}, {gobo, map[string]any{"gobo": 1.0, "shake": 1.0}, 185}, {gobo, map[string]any{"gobo": 1.0, "shake": 0.01}, 181},
		{gobo, map[string]any{"gobo": 2.0, "shake": 1.0}, 12}, {gobo, map[string]any{"shake": 1.0}, 0}, {gobo, map[string]any{"gobo": 1.0, "scroll": 0.5}, 156},
		{spin, map[string]any{"spin": 1.0}, 190}, {spin, map[string]any{"spin": 1.0, "spinBack": 1.0}, 193}, {spin, map[string]any{"spinBack": 1.0}, 0},
	} {
		l := config.ParseLook(map[string]any{"mode": "solid", "beam": x.beam})
		if got := beamValue(x.c, &l); got != x.want {
			t.Errorf("%v: %d, want %d", x.beam, got, x.want)
		}
	}
}

func TestGradientOnAWheel(t *testing.T) {
	_, _, show := movers(t) // white, red and blue on the wheel (channel 4)
	look := map[string]any{"mode": "pattern", "pattern": "Gradient", "color": "#ff0000", "colors": []any{"#0000ff"}, "colorBy": "across", "low": 1.0, "high": 1.0}
	l := show(look)
	if l[0][4] != 12 || l[2][4] != 62 || l[0][3] != 255 || l[2][3] != 255 {
		t.Error("the first red, the last blue, both at full:", l)
	}
	look["colorBy"] = "brightness"
	if l = show(look); l[2][4] != 12 {
		t.Error("by brightness they stay on the main colour:", l)
	}
}
