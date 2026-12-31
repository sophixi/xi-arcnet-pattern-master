package config

import (
	"encoding/json"
	"reflect"
	"testing"
)

func fromJSON(t *testing.T, s string) (v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLookBeamAndAims(t *testing.T) {
	l := ParseLook(fromJSON(t, `{"mode":"solid","sweep":3,"beam":{"strobe":0,"focus":0,"gobo":3.2,"prism":0,"laser":1,"zoom":7},
		"pos":{"0":[0.25,2],"1":[0.5],"900":[0,0],"x":[0,0]},"spotOf":{"0":"DJ","2":" Disco ball ","3":""}}`))
	if want := (map[string]float64{"focus": 0, "gobo": 3, "zoom": 1}); !reflect.DeepEqual(l.Beam, want) {
		t.Error("beam:", l.Beam)
	}
	if want := (map[int][2]float64{0: {0.25, 1}}); !reflect.DeepEqual(l.Pos, want) {
		t.Error("pos:", l.Pos)
	}
	if want := (map[int]string{2: "Disco ball"}); !reflect.DeepEqual(l.SpotOf, want) {
		t.Error("spots:", l.SpotOf)
	}
	if l.Sweep != SweepSplit {
		t.Error("sweep:", l.Sweep)
	}
	data, _ := json.Marshal(l) // the settings file keeps it all
	if again := ParseLook(fromJSON(t, string(data))); !reflect.DeepEqual(l, again) {
		t.Errorf("after saving: %+v, want %+v", again, l)
	}
	plain := ParseLook(fromJSON(t, `{"mode":"solid","beam":{"strobe":0},"pos":{},"spotOf":{}}`))
	if plain.Beam != nil || plain.Pos != nil || plain.SpotOf != nil {
		t.Errorf("nothing set: %+v", plain)
	}
}

func TestStrobeFlashes(t *testing.T) {
	for s, want := range map[string]bool{
		`{"mode":"solid","beam":{"strobe":0.1}}`:                                                  true,
		`{"mode":"off","beam":{"strobe":0.1}}`:                                                    false,
		`{"mode":"solid","beam":{"gobo":2}}`:                                                      false,
		`{"mode":"solid","picks":[{"lights":[1],"look":{"mode":"solid","beam":{"strobe":0.5}}}]}`: true,
	} {
		l := ParseLook(fromJSON(t, s))
		if l.Flashes() != want {
			t.Error(s, "flashes:", !want)
		}
	}
}

func TestChannelBeam(t *testing.T) {
	got := parseChannels(fromJSON(t, `[
		{"job":"shutter","value":255,"beam":{"kind":"strobe","from":4,"to":103}},
		{"job":"fixed","value":0,"beam":{"kind":"wheel","slots":[2,12],"colors":["#ffffff"]}},
		{"job":"fixed","value":9,"beam":{"kind":"gobo","slots":[]}},
		{"job":"fixed","value":9,"beam":{"kind":"zoom","from":1}},
		{"job":"fixed","value":0,"beam":{"kind":"reset","from":0,"to":255}},
		{"job":"fixed","value":0}]`))
	want := []Channel{
		{Job: "shutter", Value: 255, Beam: &Beam{Kind: "strobe", From: 4, To: 103}},
		{Job: "fixed", Beam: &Beam{Kind: "wheel", Slots: []int{2, 12}, Colors: []string{"#ffffff", "#ffffff"}}},
		{Job: "fixed", Value: 9}, {Job: "fixed", Value: 9}, {Job: "fixed"}, {Job: "fixed"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestDead(t *testing.T) {
	z, err := ParseZone(map[string]any{"channels": []any{map[string]any{"job": "pan", "degrees": 630.0}, map[string]any{"job": "dimmer", "degrees": 5.0}},
		"dead": []any{[]any{[]any{[]any{0.1, 2.0}}, "what"}, nil}})
	if err != nil || !reflect.DeepEqual(z.Dead, [][][][2]float64{{{{0.1, 1}}, {}}, {{}}}) || z.Channels[0].Degrees != 630 || z.Channels[1].Degrees != 0 {
		t.Error(z.Dead, z.Channels, err)
	}
	next, err := z.WithSetup(map[string]any{"name": "Other"})
	if err != nil || len(next.Dead) != 2 {
		t.Error("another name drops the dead zones:", next.Dead, err)
	}
}
