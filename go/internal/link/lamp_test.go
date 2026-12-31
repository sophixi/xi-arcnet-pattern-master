package link

import "testing"

func TestLampOnce(t *testing.T) {
	r := &rig{dir: t.TempDir(), t: 1e9}
	r.begin(t, map[string]any{"config_version": 2})
	say := func(version string, in ...LampIn) { r.synced(&State{Changed: true, Version: version, Lamps: in}, nil) }
	off := LampIn{Zone: "g1", ID: "a"}
	say("1", off)
	first, ok := r.eng.Lamps["g1"]
	if !ok || first.On {
		t.Fatal(r.eng.Lamps)
	}
	r.step(20)
	say("2", off) // still in the answer: once is enough
	if r.eng.Lamps["g1"] != first {
		t.Fatal("done twice")
	}
	r.Mode = Local
	say("3", LampIn{Zone: "g1", ID: "b", On: true})
	if l := r.eng.Lamps["g1"]; !l.On || l.Start == first.Start {
		t.Fatal("not in local mode:", l)
	}
	say("4", LampIn{Zone: "", ID: "c"}, LampIn{Zone: "g2"})
	if len(r.eng.Lamps) != 1 {
		t.Fatal(r.eng.Lamps)
	}
}
