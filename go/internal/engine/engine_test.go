package engine

import (
	"fmt"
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
