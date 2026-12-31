package engine

import (
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

type lastSent struct{ data map[int][]byte }

func (s *lastSent) Send(_ string, port int, data []byte) { s.data[port] = append([]byte(nil), data...) }
func (s *lastSent) End()                                 {}

func TestLamps(t *testing.T) {
	const lamp = 7
	e, z, show := movers(t)
	out := &lastSent{map[int][]byte{}}
	e.Net = out
	now := 100.0
	e.Mono = func() float64 { return now }
	z.Channels[lamp].Lamp = &config.Lamp{Off: 102, On: 202}
	want := func(what string, v ...uint8) {
		t.Helper()
		for i, l := range show(nil) {
			if l[lamp] != v[i] {
				t.Errorf("%s: mover %d at %d, want %d", what, i+1, l[lamp], v[i])
			}
		}
	}
	want("nobody asked", 0, 0, 0)
	e.Lamps = map[string]Lamp{z.ID: {On: false, Start: now}}
	want("one after another", 102, 0, 0)
	now += 2.5
	want("all", 102, 102, 102)
	now += 3
	want("the first is done", 0, 102, 102)

	e.Blackout = true
	e.Tick(0.05)
	n := len(z.Channels)
	for i, v := range out.data[0] {
		if w := i == n+lamp || i == 2*n+lamp; w != (v == 102) || !w && v != 0 {
			t.Fatalf("blackout, channel %d at %d", i+1, v)
		}
	}
	now += 3
	e.Tick(0.05)
	for i, v := range out.data[0] {
		if v != 0 {
			t.Fatalf("blackout again, channel %d at %d", i+1, v)
		}
	}
	e.Blackout = false
	e.Lamps[z.ID] = Lamp{On: true, Start: now}
	want("on", 202, 0, 0)
	now += 60
	want("over", 0, 0, 0)

	// Find and check goes through every channel: full on this one resets the light
	light, channel := 1, lamp
	e.Test = &Test{Zone: z.ID, Until: e.Clock() + 100, Light: &light, Channel: &channel}
	want("checking the channel", 0, 0, 0)
}
