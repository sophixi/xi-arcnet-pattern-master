package link

import (
	"encoding/json"
	"testing"
	"time"
)

type caught struct{ frames int }

func (c *caught) Send(_ string, _ int, data []byte) {
	for _, v := range data {
		if v > 0 {
			c.frames++
			return
		}
	}
}
func (c *caught) End() {}

func TestByHand(t *testing.T) {
	r := &rig{dir: t.TempDir(), t: 1e9}
	r.begin(t, map[string]any{"config_version": 2, "zones": []any{}})
	r.eng.Cfg.BookingToken, r.Status = "k", Paired
	out := &caught{}
	r.eng.Net = out
	lit := func(what string, want bool) {
		t.Helper()
		r.eng.Tick(0.05)
		out.frames = 0
		r.eng.Tick(0.05)
		if (out.frames > 0) != want {
			t.Fatalf("%s: lit %v", what, out.frames > 0)
		}
	}
	white := map[string]any{"g1": map[string]any{"mode": "solid", "color": "#ffffff"}}
	at := r.wall().Add(20 * time.Second).UTC().Format(time.RFC3339)
	n := 0
	say := func(pressed string, more func(*State)) {
		n++
		s := parsed(t, map[string]any{"changed": true, "version": string(rune('a' + n)), "sceneId": "s1",
			"scenes": []any{map[string]any{"id": "s1", "looks": white}, map[string]any{"id": "s2", "looks": white}},
			"cues":   []any{map[string]any{"id": "c", "at": at, "sceneId": "s2"}},
			"groups": []any{map[string]any{"id": "g1", "ip": "2.0.0.5", "count": 1, "start": 1, "byHand": true, "pressed": pressed,
				"channels": []any{map[string]any{"job": "dimmer"}}}}})
		if more != nil {
			more(s)
		}
		r.synced(s, nil)
	}
	say("", nil)
	lit("added while a scene plays", false)
	say("1", nil)
	lit("someone pressed", true)
	say("", nil)
	lit("the press ran out, the lights stay", true)
	r.step(30)
	r.fireCues(r.wall())
	if r.eng.Cfg.CurrentScene != "s2" {
		t.Fatal("the cue didn't fire")
	}
	lit("the schedule", false)
	say("1", nil)
	lit("the same press again", false)
	say("2", nil)
	lit("a new one", true)

	// a playlist on the schedule, too
	say("2", func(s *State) {
		s.Cues = parsed(t, map[string]any{"cues": []any{map[string]any{"id": "c2", "at": r.wall().Add(20 * time.Second).UTC().Format(time.RFC3339), "sceneId": "s1",
			"playlist": map[string]any{"id": "p", "run": "r", "from": "b", "repeat": true, "items": []any{map[string]any{"id": "b", "scene": "s1", "seconds": 60}}}}}}).Cues
	})
	lit("still on", true)
	r.step(30)
	r.fireCues(r.wall())
	if r.state.Playlist == nil {
		t.Fatal("the playlist didn't start")
	}
	lit("a playlist on the schedule", false)
	r.Tap(Tap{Kind: "scene", SceneID: "s1"})
	lit("a tap", true)

	// the program starts again, on the saved settings
	b, _ := json.Marshal(r.eng.Cfg)
	var saved map[string]any
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	r.begin(t, saved)
	r.eng.Net = out
	if r.eng.Cfg.CurrentScene != "s1" || r.state == nil {
		t.Fatal("not where it was")
	}
	lit("a restart", false)
	say("2", nil)
	lit("its last press, straight after", false)
	r.Tap(Tap{Kind: "scene", SceneID: "s2"})
	lit("a tap on the backup page", true)
}

func parsed(t *testing.T, m map[string]any) *State {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := new(State)
	if err := s.UnmarshalJSON(b); err != nil {
		t.Fatal(err)
	}
	return s
}
