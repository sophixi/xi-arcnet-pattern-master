package engine

import (
	"fmt"
	"math"
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/patterns"
)

type nowhere struct{}

func (nowhere) Send(string, int, []byte) {}
func (nowhere) End()                     {}

// bigVenue is the array plus `extra` zones of 16 RGB lights, each with its own pattern.
func bigVenue(t testing.TB, extra int) *Engine {
	zones := []any{map[string]any{"id": "array", "rows": 12, "cols": 35, "layout": "L", "row_per_universe": true, "subnet": 3, "ip": "2.0.0.200"}}
	for i := range extra {
		k := patterns.All[i%len(patterns.All)]
		zones = append(zones, map[string]any{"id": fmt.Sprint("z", i), "area": fmt.Sprint("Area ", i/8), "rows": 1, "cols": 16, "layout": "RGB",
			"ip": "2.0.0.101", "net": 1, "subnet": i / 160, "universe": i / 10 % 16, "start_channel": i%10*48 + 1,
			"look": map[string]any{"mode": "pattern", "pattern": k.Name, "color": "#ff2010", "colors": []any{"#2040ff"}, "colorBy": "across"}})
	}
	cfg, err := config.Parse(map[string]any{"config_version": 2, "zones": zones})
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg, t.TempDir(), nowhere{})
}

func BenchmarkFrame(b *testing.B) {
	for _, n := range []int{0, 30, 60, 120, 500, 1000} {
		b.Run(fmt.Sprint(n, " extra zones"), func(b *testing.B) {
			e := bigVenue(b, n)
			for b.Loop() {
				e.Tick(1.0 / 60)
			}
		})
	}
}

// A pattern that has run for days must move as smoothly as a new one (the Python app once stuttered after three).
func TestRunsForDays(t *testing.T) {
	for _, k := range patterns.All {
		e := bigVenue(t, 0)
		z := &e.Cfg.Zones[0]
		e.SetLook(z, config.ParseLook(map[string]any{"mode": "pattern", "pattern": k.Name}), 0, nil)
		frozen := func() (n int) {
			var last []uint8
			for range 240 {
				e.Tick(1.0 / 60)
				now := e.ZoneGrid(z.ID).Pix
				if string(now) == string(last) {
					n++
				}
				last = now
			}
			return n
		}
		fresh := frozen()
		e.state(z.ID).sources["cur"].t += 3 * 24 * 3600
		e.Tick(1.0 / 60)
		if after := frozen(); after > fresh+60 {
			t.Errorf("%s: %d still frames of 240 after three days, %d when new", k.Name, after, fresh)
		}
	}
}

// One zone going wrong leaves the others playing.
func TestOneBadZone(t *testing.T) {
	e := bigVenue(t, 3)
	e.Cfg.Zones[2].Look.Pattern = "No such pattern"
	e.Tick(0.1)
	if e.Problem() == "" || e.ZoneGrid("z0") == nil || e.ZoneGrid("z2") == nil {
		t.Errorf("problem %q", e.Problem())
	}
}

// A tapped tempo speeds up patterns, colours and timelines; where Beat sync follows a deck, the deck wins.
func TestTappedTempo(t *testing.T) {
	e := bigVenue(t, 1)
	now := 0.0
	e.Clock, e.Mono, e.Tracker.Clock = func() float64 { return now }, func() float64 { return now }, func() float64 { return now }
	run := func(seconds float64) (pattern, beats, colours float64) {
		s := e.state("z0").sources
		at := func() float64 {
			for _, x := range s {
				return x.t
			}
			return 0
		}
		p, b, c := at(), e.beatClock, e.colourClock
		for range int(seconds * 50) {
			now += 0.02
			e.Tick(0.02)
		}
		return at() - p, e.beatClock - b, e.colourClock - c
	}
	run(1)
	expect := func(what string, want float64) {
		t.Helper()
		p, b, c := run(2)
		if math.Abs(p-want) > 1e-6 || math.Abs(b-want) > 1e-6 || math.Abs(c-want) > 1e-6 {
			t.Fatalf("%s: moved %v, %v and %v in 2 seconds, want %v", what, p, b, c, want)
		}
	}
	expect("no tempo", 2)
	e.Tracker.Tap(180, 0.1)
	expect("180 BPM", 3)
	// a timeline that begins now begins on the nearest beat
	if start, beats := e.timelineStart(), (now-0.1)*3; math.Abs((e.beatClock-start)*2-(beats-math.Round(beats))) > 1e-6 {
		t.Fatal("timeline off the beat")
	}
	e.Tracker.Tap(60, 0)
	expect("60 BPM", 1)

	deck := make([]byte, 96) // a CDJ at 120 BPM
	copy(deck, "Qspt1WmJOL")
	deck[0x0a], deck[0x21], deck[0x55], deck[0x5a], deck[0x5b], deck[0x5c] = 0x28, 2, 0x10, 12000>>8, 12000&0xff, 1
	play := func(seconds float64) (beats, colours float64) {
		b, c := e.beatClock, e.colourClock
		for i := range int(seconds * 50) {
			if i%25 == 0 {
				e.Tracker.Feed(deck)
			}
			now += 0.02
			e.Tick(0.02)
		}
		return e.beatClock - b, e.colourClock - c
	}
	if b, c := play(2); math.Abs(b-1) > 1e-6 || math.Abs(c-1) > 1e-6 {
		t.Fatal("Beat sync is off, so the tap should count:", b, c)
	}
	e.Beat.On = true
	play(1)
	if b, c := play(2); math.Abs(b-2) > 0.05 || math.Abs(c-1) > 1e-6 {
		t.Fatal("Beat sync follows the deck, the rest the tap:", b, c)
	}
	e.Beat.On = false
	e.Tracker.Tap(0, 0)
	expect("tempo off", 2)
}
