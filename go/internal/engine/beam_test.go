package engine

import (
	"slices"
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

// movers is three beam lights: pan, tilt, shutter, dimmer, colour wheel, gobo, focus.
func movers(t *testing.T) (*Engine, *config.Zone, func(look map[string]any) [][]uint8) {
	cfg, err := config.Parse(map[string]any{"config_version": 2, "zones": []any{map[string]any{
		"id": "gm", "area": "Stage", "ip": "2.0.0.101", "rows": 1, "cols": 3, "source": "booking",
		"channels": []any{
			map[string]any{"job": "pan"}, map[string]any{"job": "tilt"},
			map[string]any{"job": "shutter", "value": 255.0, "beam": map[string]any{"kind": "strobe", "from": 4.0, "to": 104.0}},
			map[string]any{"job": "dimmer"},
			map[string]any{"job": "fixed", "value": 0.0, "beam": map[string]any{"kind": "wheel", "slots": []any{2.0, 12.0, 62.0}, "colors": []any{"#ffffff", "#ff0000", "#0000ff"}}},
			map[string]any{"job": "fixed", "value": 0.0, "beam": map[string]any{"kind": "gobo", "slots": []any{2.0, 7.0, 12.0}}},
			map[string]any{"job": "fixed", "value": 128.0, "beam": map[string]any{"kind": "focus", "from": 0.0, "to": 255.0}},
			map[string]any{"job": "fixed", "value": 0.0},
		},
		"spots": map[string]any{
			"Parked":     []any{[]any{0.5, 0.5}, []any{0.5, 0.5}, []any{0.5, 0.5}},
			"DJ":         []any{[]any{0.1, 0.2}, []any{0.2, 0.2}, []any{0.3, 0.2}},
			"Disco ball": []any{[]any{0.6, 0.8}, []any{0.7, 0.8}, []any{0.8, 0.8}},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg, t.TempDir(), nowhere{})
	z := &e.Cfg.Zones[0]
	return e, z, func(look map[string]any) [][]uint8 {
		if look != nil {
			e.SetLook(z, config.ParseLook(look), 0, nil)
		}
		e.Tick(0.05)
		return slices.Collect(slices.Chunk(e.state(z.ID).enc, len(z.Channels)))
	}
}

func same(t *testing.T, what string, got []uint8, want ...uint8) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func TestBeam(t *testing.T) {
	e, _, show := movers(t)
	l := show(map[string]any{"mode": "solid", "color": "#200000"})
	same(t, "nothing set but a dark red", l[0], 128, 128, 255, 255, 12, 0, 128, 0)
	l = show(map[string]any{"mode": "solid", "color": "#ffffff", "beam": map[string]any{"strobe": 0.5, "gobo": 2.0, "focus": 0.0},
		"picks": []any{map[string]any{"lights": []any{1.0}, "look": map[string]any{"mode": "solid", "color": "#1030ff", "beam": map[string]any{"gobo": 60.0}}}}})
	same(t, "strobe, gobo, focus", l[0], 128, 128, 54, 255, 2, 12, 0, 0)
	same(t, "one light by itself, with a gobo it hasn't got", l[1], 128, 128, 255, 255, 62, 0, 128, 0)

	e.Flash = &Flash{Zones: map[string][]int{"gm": {0}}, Until: e.Mono() + 60}
	l = show(nil)
	same(t, "flashed: open and white", l[0], 128, 128, 255, 255, 0, 0, 128, 0)
	same(t, "the next one isn't", l[2], 128, 128, 54, 255, 2, 12, 0, 0)
	e.Flash.Strobe = 0.5
	l = show(nil)
	same(t, "flashed with strobe", l[0], 128, 128, 54, 255, 0, 0, 128, 0)
	e.Flash = nil
	e.Aim = &Aim{Zone: "gm", Light: 1, Pan: 0.2, Tilt: 0.5, Until: e.Clock() + 60, Solo: true}
	if l = show(nil); l[0][3] != 0 || l[1][3] != 255 || l[2][3] != 0 || l[1][0] != 51 {
		t.Error("aiming one mover should light that one alone:", l)
	}
	e.Aim = nil
	e.Blackout = true
	if l = show(nil); l[0][3] != 0 {
		t.Error("blackout leaves the dimmer at", l[0][3])
	}
}

func TestAimsByHand(t *testing.T) {
	_, z, show := movers(t)
	pan := func(l [][]uint8) [3]uint8 { return [3]uint8{l[0][0], l[1][0], l[2][0]} }
	at := func(v float64) uint8 { return uint8(int(v*65535+0.5) >> 8) }
	if got := pan(show(map[string]any{"mode": "solid", "aim": "DJ|Disco ball", "sweep": 3.0})); got != [3]uint8{at(0.1), at(0.7), at(0.3)} {
		t.Error("split between two spots:", got)
	}
	look := map[string]any{"mode": "solid", "aim": "DJ", "pos": map[string]any{"0": []any{1.0, 0.5}}, "spotOf": map[string]any{"1": "Disco ball", "2": "Gone"}}
	settle := func() [][]uint8 {
		for range 120 {
			show(nil)
		}
		return show(nil)
	}
	show(look)
	if got := pan(settle()); got != [3]uint8{255, at(0.7), at(0.5)} {
		t.Error("one by hand, one on its own spot, one on a spot that's gone:", got)
	}
	look["pos"] = map[string]any{"0": []any{0.0, 0.5}}
	first := pan(show(look))[0]
	if first == 0 || first == 255 {
		t.Error("a drag should glide, not jump:", first)
	}
	if got := pan(settle())[0]; got != 0 {
		t.Error("and arrive:", got)
	}
	// a move time slows a new spot down, and it still gets there
	slow := map[string]any{"mode": "solid", "aim": "Disco ball", "moveTime": 2.0}
	from := pan(show(map[string]any{"mode": "solid", "aim": "DJ"}))
	if got := pan(show(slow)); got[0] <= from[0] || got[0] >= at(0.6) {
		t.Error("two seconds to the disco ball started with", from, "then", got)
	}
	for range 400 {
		show(nil)
	}
	if got := pan(show(nil)); got != [3]uint8{at(0.6), at(0.7), at(0.8)} {
		t.Error("the slow move ended at", got)
	}
	z.Spots = nil // a light with no saved spots can be pointed too
	show(look)
	if got := pan(settle()); got != [3]uint8{0, at(0.5), at(0.5)} {
		t.Error("without spots:", got)
	}
}

// XI Booking's swatches on the SHEHDS mover's wheel, the same list as its lighting-remote.test.ts.
func TestNearestColour(t *testing.T) {
	wheel := []string{"#ffffff", "#ff0000", "#ff8000", "#ffff00", "#00ff00", "#00ffff", "#0000ff", "#8000ff", "#ff00ff", "#00ff80", "#ff0080", "#0080ff", "#ffa84f", "#ffbf00", "#e9e9ff"}
	for want, slot := range map[string]string{
		"#ef4444": "#ff0000", "#f59e0b": "#ffbf00", "#fde68a": "#ffa84f", "#ffffff": "#ffffff", "#2dd4bf": "#00ffff",
		"#3b82f6": "#0080ff", "#7c3aed": "#8000ff", "#ec4899": "#ff0080", "#fff0f0": "#ffffff", "#000000": "#ffffff",
	} {
		if got := wheel[nearestColour(wheel, want)]; got != slot {
			t.Errorf("%s went to %s, not %s", want, got, slot)
		}
	}
}
