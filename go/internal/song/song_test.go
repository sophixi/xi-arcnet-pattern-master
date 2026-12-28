package song

import (
	"math"
	"testing"
)

func TestGrid(t *testing.T) {
	g := Grid{FirstBeatMS: 100, Beats: 64, Tempo: []Tempo{{0, 120}, {8, 60}, {12, 150}}}
	for beat, ms := range map[float64]float64{-2: -900, 0: 100, 8: 4100, 10: 6100, 12: 8100, 17: 10100} {
		if got := g.MS(beat); math.Abs(got-ms) > 1e-6 {
			t.Errorf("beat %v is at %v ms, want %v", beat, got, ms)
		}
		if got := g.Beat(ms); math.Abs(got-beat) > 1e-9 {
			t.Errorf("%v ms is beat %v, want %v", ms, got, beat)
		}
	}
	if g.BPM(-1) != 120 || g.BPM(9) != 60 || g.BPM(500) != 150 {
		t.Error("the wrong tempo")
	}
}

func TestRefusesWhatCantBePlayed(t *testing.T) {
	for _, bad := range []string{
		`{`, `{}`, `{"songId":"../x","grid":{"beats":4,"tempo":[{"beat":0,"bpm":120}]}}`,
		`{"songId":"a","grid":{"beats":4,"tempo":[]}}`, `{"songId":"a","grid":{"beats":4,"tempo":[{"beat":0,"bpm":0}]}}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Error("took", bad)
		}
	}
	s, err := Parse([]byte(`{"songId":"a","grid":{"beats":4,"tempo":[{"beat":0,"bpm":120}]},
		"lanes":[{"area":"Stage","blocks":[{"beat":2,"beats":2},{"beat":0,"beats":2},{"beat":1,"beats":0}]}],
		"hits":[{"beat":0,"beats":1,"kind":"strobe","every":0},{"beat":0,"beats":1,"kind":"white"}]}`))
	if err != nil || len(s.Lanes[0].Blocks) != 2 || s.Lanes[0].Blocks[0].Beat != 0 || len(s.Hits) != 1 {
		t.Error(s, err)
	}
}
