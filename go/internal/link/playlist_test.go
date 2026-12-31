package link

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPlaylist(t *testing.T) {
	zone := map[string]any{"id": "z", "rows": 1, "cols": 4, "layout": "RGB", "ip": "2.0.0.101"}
	settings := map[string]any{"config_version": 2, "zones": []any{zone}, "booking_token": "tok"}
	r := &rig{dir: t.TempDir(), t: 1e9}
	r.begin(t, settings)
	r.Status = Paired
	say := func(version, run, from string, blocks ...any) {
		t.Helper()
		s := new(State)
		scene := func(id, color string) any {
			return map[string]any{"id": id, "name": id, "fadeSeconds": 0, "looks": map[string]any{"z": map[string]any{"mode": "solid", "color": color}}}
		}
		m := map[string]any{"changed": true, "version": version, "sceneId": "a", "scenes": []any{scene("a", "#ff0000"), scene("b", "#00ff00")}}
		if len(blocks) > 0 {
			m["playlist"] = map[string]any{"id": "list", "run": run, "from": from, "repeat": true, "items": blocks}
		}
		if err := s.UnmarshalJSON(asBytes(t, m)); err != nil {
			t.Fatal(err)
		}
		r.synced(s, nil)
	}
	run := func(seconds float64) {
		for range int(seconds * 10) {
			r.step(0.1)
			r.eng.Tick(0.1)
			r.Tick()
		}
	}
	on := func(block, scene string) {
		t.Helper()
		p := r.status().Playlist
		if p == nil || p.Block != block || p.ID != "list" || r.eng.Cfg.CurrentScene != scene {
			t.Fatalf("%+v on scene %s, want block %s on %s", p, r.eng.Cfg.CurrentScene, block, scene)
		}
	}
	one, two := map[string]any{"id": "1", "scene": "a", "seconds": 20}, map[string]any{"id": "2", "scene": "b", "beats": 8}
	say("1", "r1", "1", one, two)
	on("1", "a")
	run(21)
	on("2", "b")
	say("2", "r1", "1", two, one) // changed while it plays: still in its block
	on("2", "b")
	if from := r.state.Playlist.From; from != "2" {
		t.Fatal("a restart would go back to", from)
	}

	// a restart without the internet
	saved := asJSON(t, r.Cache())
	settings["link_cache"] = saved
	r.begin(t, settings)
	on("2", "b")
	run(5)
	on("1", "a")

	say("3", "r2", "2", one, two) // skipped ahead
	on("2", "b")
	r.Tap(Tap{Kind: "scene", SceneID: "a"})
	if r.status().Playlist != nil || r.state.Playlist != nil {
		t.Fatal("a scene picked by hand ends the playlist")
	}
	say("4", "", "")
	if r.eng.Autopilot != nil {
		t.Fatal("still on")
	}
}

// A playlist on the schedule starts by itself, also when XI Booking can't be reached.
func TestPlaylistCue(t *testing.T) {
	zone := map[string]any{"id": "z", "rows": 1, "cols": 4, "layout": "RGB", "ip": "2.0.0.101"}
	r := &rig{dir: t.TempDir(), t: 1e9}
	r.begin(t, map[string]any{"config_version": 2, "zones": []any{zone}, "booking_token": "tok"})
	r.Status = Paired
	run := func(seconds float64) {
		for range int(seconds * 10) {
			r.step(0.1)
			r.eng.Tick(0.1)
			r.Tick()
		}
	}
	scene := func(id, color string) any {
		return map[string]any{"id": id, "name": id, "fadeSeconds": 0, "looks": map[string]any{"z": map[string]any{"mode": "solid", "color": color}}}
	}
	list := map[string]any{"id": "list", "run": "r1", "from": "1", "repeat": false, "items": []any{
		map[string]any{"id": "1", "scene": "a", "seconds": 20}, map[string]any{"id": "2", "scene": "b", "seconds": 20}}}
	gone := map[string]any{"id": "gone", "run": "r2", "from": "1", "repeat": true, "items": []any{map[string]any{"id": "1", "scene": "nope", "seconds": 20}}}
	cue := func(id string, after int, list any) any {
		return map[string]any{"id": id, "at": stamp(r.wall().Add(time.Duration(after) * time.Second)), "sceneId": "a", "label": id, "playlist": list}
	}
	m := map[string]any{"changed": true, "version": "1", "sceneId": "b", "blackout": true, "scenes": []any{scene("a", "#ff0000"), scene("b", "#00ff00")},
		"cues": []any{cue("doors", 10, list), cue("late", 100, gone)}}
	say := func() {
		s := new(State)
		if err := s.UnmarshalJSON(asBytes(t, m)); err != nil {
			t.Fatal(err)
		}
		r.synced(s, nil)
	}
	say()
	run(12)
	if p := r.status().Playlist; p == nil || p.Run != "r1" || p.Block != "1" || r.eng.Cfg.CurrentScene != "a" || r.eng.Blackout {
		t.Fatalf("%+v on %s", p, r.eng.Cfg.CurrentScene)
	}
	if n := len(r.reports); n != 1 || r.reports[0].change.What.Cue != "doors" {
		t.Fatal("not reported:", n)
	}
	if !r.Tap(Tap{Kind: "colour", Name: "Red", Target: "*"}) { // on top of it
		t.Fatal("no colour")
	}
	run(10)
	// recorded: the same run comes back, and carries on
	r.reports = nil
	m["version"], m["sceneId"], m["blackout"], m["playlist"] = "2", "a", false, list
	say()
	run(10)
	if p := r.status().Playlist; p == nil || p.Block != "2" || r.eng.Cfg.CurrentScene != "b" {
		t.Fatalf("started over: %+v on %s", p, r.eng.Cfg.CurrentScene)
	}
	run(80) // nothing on that one can be played: its one scene is
	if r.status().Playlist != nil || r.eng.Cfg.CurrentScene != "a" {
		t.Fatal("still on", r.eng.Cfg.CurrentScene)
	}
}

// A cue whose scene was deleted leaves the running playlist alone, and says so.
func TestCueWithoutItsScene(t *testing.T) {
	r := &rig{dir: t.TempDir(), t: 1e9}
	r.begin(t, map[string]any{"config_version": 2, "booking_token": "tok",
		"zones": []any{map[string]any{"id": "z", "rows": 1, "cols": 4, "layout": "RGB", "ip": "2.0.0.101"}}})
	r.Status = Paired
	m := map[string]any{"changed": true, "version": "1", "sceneId": "a",
		"scenes":   []any{map[string]any{"id": "a", "name": "a", "looks": map[string]any{"z": map[string]any{"mode": "solid", "color": "#ff0000"}}}},
		"playlist": map[string]any{"id": "list", "run": "r1", "from": "1", "repeat": true, "items": []any{map[string]any{"id": "1", "scene": "a", "seconds": 500}}},
		"cues":     []any{map[string]any{"id": "c", "at": stamp(r.wall().Add(5 * time.Second)), "sceneId": "deleted", "label": "Doors"}}}
	s := new(State)
	if err := s.UnmarshalJSON(asBytes(t, m)); err != nil {
		t.Fatal(err)
	}
	r.synced(s, nil)
	run := func(seconds int) {
		for range seconds {
			r.step(1)
			r.eng.Tick(1)
			r.Tick()
		}
	}
	run(8)
	if p := r.status().Playlist; p == nil || p.Run != "r1" || len(r.reports) != 0 {
		t.Fatalf("the playlist stopped: %+v, %d reports", p, len(r.reports))
	}
	if p := r.eng.Problem(); !strings.Contains(p, `"Doors"`) {
		t.Fatalf("problem %q", p)
	}
	if run(70); r.eng.Problem() != "" {
		t.Fatal("still a problem a minute later: ", r.eng.Problem())
	}
}

func asBytes(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
