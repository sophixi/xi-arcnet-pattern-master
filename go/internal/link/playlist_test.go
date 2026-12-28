package link

import (
	"encoding/json"
	"testing"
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

func asBytes(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
