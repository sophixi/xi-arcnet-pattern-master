package link

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/boxes"
)

type stageBoxes struct {
	noBoxes
	stage map[string][]int
	has   []boxes.Console
	back  int
	early bool
}

func (b *stageBoxes) Stage(p map[string][]int)  { b.stage = p }
func (b *stageBoxes) Consoles() []boxes.Console { return b.has }
func (b *stageBoxes) Settled() bool             { return !b.early }
func (b *stageBoxes) TakeBack()                 { b.back++; b.has = nil }

func TestConsoleGetsTheStage(t *testing.T) {
	zone := func(id, area, ip string, universe int) map[string]any {
		return map[string]any{"id": id, "name": id, "area": area, "ip": ip, "enabled": true, "rows": 1, "cols": 3, "layout": "RGB",
			"net": 0, "subnet": 0, "universe": universe, "look": map[string]any{"mode": "solid", "color": "#ffffff"}}
	}
	r := &rig{dir: t.TempDir(), t: 1e9}
	r.begin(t, map[string]any{"config_version": 2, "zones": []any{
		zone("array", "Ceiling", "2.0.0.200", 0), zone("bars", "Stage", "2.0.0.51", 1), zone("pars", "Front pars", "2.0.0.51", 0)}})
	b := &stageBoxes{early: true}
	r.boxes = b
	tick := func() map[string][]byte {
		r.step(0.3)
		clear(r.out)
		r.Tick()
		r.eng.Tick(0.1)
		return r.out
	}
	if out := tick(); len(out) != 1 {
		t.Fatal("before anyone could answer, only the array should get light:", out)
	}
	b.early = false
	if out := tick(); len(out) != 3 || len(b.stage) != 1 || len(b.stage["2.0.0.51"]) != 2 {
		t.Fatal(out, b.stage)
	}
	b.has = []boxes.Console{{IP: "2.0.0.77", Name: "MagicQ", Boxes: []string{"2.0.0.51"}, Since: time.Unix(0, 0)}}
	r.eng.Blackout = true
	if out := tick(); len(out) != 1 || out["2.0.0.200 0:0:0"] == nil {
		t.Fatal("a blackout must not reach the console's box:", out)
	}
	r.eng.Blackout = false
	r.eng.Cfg.Zones[1].Enabled = false // no dark frames for a zone switched off meanwhile either
	if out := tick(); len(out) != 1 {
		t.Fatal(out)
	}
	r.eng.Cfg.Zones[1].Enabled = true
	raw, _ := json.Marshal(r.status().Consoles)
	if string(raw) != `[{"ip":"2.0.0.77","name":"MagicQ","boxes":["2.0.0.51"],"since":"1970-01-01T00:00:00.000Z"}]` || r.Page().Console != "MagicQ" {
		t.Fatal(string(raw), r.Page().Console)
	}
	if !r.dirty || r.nextStatus != 0 {
		t.Fatal("XI Venue Management should hear at once")
	}
	r.Tap(Tap{Kind: "takeBack"})
	if out := tick(); len(out) != 3 || b.back != 1 {
		t.Fatal(out)
	}
	gone := &State{Changed: true, Version: "1", ConsoleGone: &Request{ID: "x"}}
	r.synced(gone, nil)
	r.synced(gone, nil)
	if b.back != 2 {
		t.Fatal("once per press:", b.back)
	}
}
