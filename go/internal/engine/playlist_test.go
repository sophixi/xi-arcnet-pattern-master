package engine

import (
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

func playlistVenue(t *testing.T) (*Engine, func(seconds float64)) {
	e := bigVenue(t, 1)
	now := 0.0
	clock := func() float64 { return now }
	e.Clock, e.Mono, e.Tracker.Clock = clock, clock, clock
	for _, id := range []string{"a", "b", "c"} {
		e.Cfg.Scenes = append(e.Cfg.Scenes, config.ParseScene(map[string]any{"id": id, "name": id, "fade": 0,
			"looks": map[string]any{"z0": map[string]any{"mode": "solid", "color": "#ff0000"}}}))
	}
	return e, func(seconds float64) {
		for range int(seconds*50 + 0.5) {
			now += 0.02
			e.Tick(0.02)
		}
	}
}

func TestPlaylist(t *testing.T) {
	e, run := playlistVenue(t)
	on := func(want string, into float64) {
		t.Helper()
		if got := e.Autopilot.Stops[e.Autopilot.Index].ID; got != want || e.BlockTime() < into-0.05 || e.BlockTime() > into+0.05 {
			t.Fatalf("on block %s for %.2f, want %s for %.2f", got, e.BlockTime(), want, into)
		}
	}
	list := func(run, from string) Autopilot {
		return Autopilot{Scenes: []string{"a", "gone", "b", "b", "c"}, Run: run, From: from,
			Stops: []Stop{{ID: "1", Seconds: 20}, {ID: "x", Seconds: 5}, {ID: "2", Beats: 16}, {ID: "3", Seconds: 5}, {ID: "4", Seconds: 10}}}
	}
	start := func(a Autopilot) {
		e.SetAutopilot(a)
		e.ApplyScene(e.Autopilot.Scenes[e.Autopilot.Index], nil, nil, nil)
	}
	start(list("r1", ""))
	run(19.5)
	on("1", 19.5)
	run(1) // the scene that's gone is passed over; 16 beats are 8 seconds
	on("2", 1)
	if e.Cfg.CurrentScene != "b" {
		t.Fatal(e.Cfg.CurrentScene)
	}
	e.Tracker.Tap(60, 0) // half as fast: 14 beats take 14 seconds
	run(13)
	on("2", 14)
	run(3)
	on("3", 1) // the same scene again, by the clock
	e.Tracker.Tap(0, 0)
	e.Paused = true
	run(30)
	e.Paused = false
	on("3", 1)
	run(5)
	on("4", 1)
	run(10)
	on("1", 1) // over and over

	// other settings for the list that's on
	longer := list("r1", "4")
	longer.Stops[0].Seconds = 40
	e.SetAutopilot(longer)
	run(24)
	on("1", 25)
	// the block it's on taken out
	e.SetAutopilot(Autopilot{Scenes: []string{"c"}, Stops: []Stop{{ID: "4", Seconds: 10}}, Run: "r1"})
	on("4", 0)
	// started at a block, once
	once := list("r2", "3")
	once.Once = true
	start(once)
	on("3", 0)
	run(30)
	on("4", 25)
	e.SetAutopilot(Autopilot{Scenes: []string{"gone"}, Stops: []Stop{{ID: "1", Seconds: 1}}})
	if e.Autopilot != nil {
		t.Fatal("nothing to play, but on")
	}
}

// Loops end where the scene's own timeline does, also when it began on the beat before or after.
func TestPlaylistOnTheBeat(t *testing.T) {
	e, run := playlistVenue(t)
	e.Tracker.Tap(120, 0.2)
	e.SetAutopilot(Autopilot{Scenes: []string{"a", "b"}, Stops: []Stop{{ID: "1", Seconds: 1.4}, {ID: "2", Beats: 8}}})
	run(1.4)
	if at := e.sceneStart - e.beatClock; at < -0.26 || at > 0.26 || e.Autopilot.Index != 1 {
		t.Fatal(at, e.Autopilot.Index)
	}
	end := e.sceneStart + 4
	for e.Autopilot.Index == 1 {
		run(0.02)
	}
	if d := e.beatClock - end; d < -1e-6 || d > 0.021 {
		t.Fatal("ended off its timeline by", d)
	}
}
