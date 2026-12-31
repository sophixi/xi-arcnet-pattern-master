package engine

import (
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

func TestByHand(t *testing.T) {
	const dimmer = 3
	e, z, show := movers(t)
	out := &lastSent{map[int][]byte{}}
	e.Net, z.ByHand = out, true
	sent := func(what string, some, lit bool) {
		t.Helper()
		clear(out.data)
		e.Tick(0.05)
		d := out.data[0]
		if (d != nil) != some || some && (d[dimmer] > 0) != lit {
			t.Errorf("%s: %v", what, d)
		}
	}
	show(look("DJ")) // a scene was already on when they were added
	sent("just added", false, false)
	e.Blackout = true
	sent("blackout: zeros would swing the heads round", false, false)
	e.Blackout = false
	e.Song = &Song{}
	sent("a song", false, false)
	e.Song = nil

	e.ByPerson()
	sent("someone played a scene", true, true)
	at := out.data[0][0]
	e.ByItself(map[string]bool{z.ID: true})
	sent("the next scene by itself, but someone set these", true, true)
	e.ByItself(nil)
	show(look("Disco ball"))
	sent("the schedule took over", true, false)
	if out.data[0][0] != at {
		t.Error("dark heads moved")
	}
	e.ByPerson(z.ID)
	sent("someone again", true, true)

	// other lights on the same box don't notice
	e.ByItself(nil)
	e.Cfg.Zones = append(e.Cfg.Zones, *z)
	o := &e.Cfg.Zones[1]
	o.ID, o.ByHand, o.StartChannel = "other", false, 100
	e.SetLook(o, config.ParseLook(look("DJ")), 0, nil)
	sent("next to other lights", true, false)
	if out.data[0][99+dimmer] == 0 {
		t.Error("the others went dark")
	}
}

func TestByHandAutopilot(t *testing.T) {
	e, z, show := movers(t)
	z.ByHand = true
	a := config.Scene{ID: "a", Looks: map[string]config.Look{z.ID: config.ParseLook(look("DJ"))}}
	b := a
	b.ID = "b"
	e.Cfg.Scenes = []config.Scene{a, b}
	e.ApplyScene("a", nil, nil, nil)
	e.ByPerson()
	if show(nil)[0][3] == 0 {
		t.Fatal("dark")
	}
	e.SetAutopilot(Autopilot{Scenes: []string{"a", "b"}, Loops: 1, BPM: 300})
	for range 200 {
		e.Tick(0.1)
	}
	if show(nil)[0][3] != 0 {
		t.Fatal("Autopilot lit them")
	}
}
