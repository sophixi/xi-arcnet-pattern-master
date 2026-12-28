package engine

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/song"
)

// The lights against what the show editor draws (testdata/song-parity.mts writes the numbers).
func TestSongMatchesTheEditor(t *testing.T) {
	data, err := os.ReadFile("../../testdata/song-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Map, Venue map[string]any
		Show       json.RawMessage
		Samples    []struct {
			Beat  float64
			Zones map[string]json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	show, err := song.Parse(g.Show)
	if err != nil {
		t.Fatal(err)
	}
	places := len(g.Map["xy"].([]any))
	cfg, err := config.Parse(map[string]any{"config_version": 2, "zones": []any{
		map[string]any{"id": "stage", "area": "Stage", "ip": "2.0.0.1", "rows": 1, "cols": places, "layout": "RGB"},
		map[string]any{"id": "front", "area": "Front", "ip": "2.0.0.1", "universe": 1, "rows": 1, "cols": 7, "layout": "RGB"},
		map[string]any{"id": "array", "area": "", "ip": "2.0.0.200", "rows": 12, "cols": 35, "layout": "L", "row_per_universe": true}}})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Zones[0].Map = config.ParseMap(g.Map, places)
	e := New(cfg, t.TempDir(), nowhere{})
	e.Venue = VenueMaps(g.Venue, cfg.Zones)
	if len(e.Venue) != 3 || cfg.Zones[0].Map == nil {
		t.Fatal("the lights have no places")
	}
	e.Song = &Song{Show: show}
	e.Tick(1)
	lit := 0
	for n := range g.Samples { // backwards: nothing may depend on what was before
		s := g.Samples[len(g.Samples)-1-n]
		e.Song = &Song{Show: show, Beat: s.Beat}
		e.Tick(0.01)
		for id, raw := range s.Zones {
			grid := e.ZoneGrid(id).Pix
			var want [][]float64
			if id == "array" { // every 11th bulb, brightness only
				var v []float64
				json.Unmarshal(raw, &v)
				for _, x := range v {
					want = append(want, []float64{x})
				}
			} else {
				json.Unmarshal(raw, &want)
			}
			miss, most := 0.0, 0.0
			for i, w := range want {
				at := i * 3
				if id == "array" {
					at = i * 11 * 3
				}
				worst := 0.0
				for k, x := range w {
					worst = max(worst, math.Abs(x-float64(grid[at+k])))
					most = max(most, x)
				}
				miss += worst / 255 / float64(len(want))
			}
			if most > 0 {
				lit++
			}
			// the editor averages less finely where a pattern is soft
			if len(want) == 0 || miss > 0.06 {
				t.Errorf("%s at beat %.2f: off by %.3f", id, s.Beat, miss)
			}
		}
	}
	if lit < 80 {
		t.Error("too little to compare:", lit)
	}
	if p := e.Problem(); p != "" {
		t.Error(p)
	}
}

// Where a song's show begins and ends the lights fade, areas it has no lane for never change, and dimmers count.
func TestSongOverTheScene(t *testing.T) {
	cfg, err := config.Parse(map[string]any{"config_version": 2, "zones": []any{
		map[string]any{"id": "a", "area": "Stage", "ip": "2.0.0.1", "rows": 1, "cols": 1, "layout": "RGB", "look": map[string]any{"mode": "solid", "color": "#ff0000"}},
		map[string]any{"id": "b", "area": "Bar", "ip": "2.0.0.1", "universe": 1, "rows": 1, "cols": 1, "layout": "RGB", "look": map[string]any{"mode": "solid", "color": "#ff0000"}}}})
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg, t.TempDir(), nowhere{})
	show, err := song.Parse([]byte(`{"songId":"s","version":1,"grid":{"beats":64,"tempo":[{"beat":0,"bpm":120}]},
		"lanes":[{"area":"Stage","blocks":[{"beat":0,"beats":64,"look":{"mode":"solid","color":"#0000ff"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	expect := func(what string, seconds float64, want [3]uint8) {
		t.Helper()
		for range int(math.Round(seconds * 100)) {
			e.Tick(0.01)
		}
		got := [3]uint8(e.ZoneGrid("a").Pix)
		for k := range want {
			if math.Abs(float64(got[k])-float64(want[k])) > 6 {
				t.Fatalf("%s: %v, want %v", what, got, want)
			}
		}
		if bar := [3]uint8(e.ZoneGrid("b").Pix); bar != [3]uint8{255, 0, 0} {
			t.Fatalf("%s: the bar changed to %v", what, bar)
		}
	}
	expect("the scene", 0.1, [3]uint8{255, 0, 0})
	e.Song = &Song{Show: show}
	expect("half way in", 0.26, [3]uint8{127, 0, 127})
	expect("the song", 0.5, [3]uint8{0, 0, 255})
	cfg.AreaLevels = map[string]float64{"Stage": 0.5}
	expect("dimmed", 0.1, [3]uint8{0, 0, 127})
	e.Song = nil
	expect("half way back", 0.26, [3]uint8{63, 0, 63})
	expect("the scene again", 0.5, [3]uint8{127, 0, 0})
	e.Song = &Song{Show: show, StayOut: map[string]bool{"a": true}}
	expect("a zone that takes no part", 1, [3]uint8{127, 0, 0})
}
