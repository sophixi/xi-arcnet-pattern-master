package beat

import (
	"math"
	"testing"
)

// packetFrom is what a CDJ sends on a beat at this tempo.
func packetFrom(device, bpm, beat int) []byte {
	b := make([]byte, 96)
	copy(b, "Qspt1WmJOL")
	b[0x0a], b[0x21], b[0x55], b[0x5c] = 0x28, byte(device), 0x10, byte(beat)
	b[0x5a], b[0x5b] = byte(bpm*100>>8), byte(bpm*100)
	return b
}

func TestTappedTempo(t *testing.T) {
	now := 100.0
	tr := NewTracker()
	tr.Clock = func() float64 { return now }
	phase := func(bar bool, want float64, ok bool) {
		t.Helper()
		if got, is := tr.Phase(bar); is != ok || math.Abs(got-want) > 1e-9 {
			t.Fatalf("phase %v %v, want %v %v", got, is, want, ok)
		}
	}
	phase(false, 0, false)
	tr.Tap(150, 99.9) // a beat every 0.4 s
	phase(false, 0.25, true)
	now += 0.4
	phase(false, 0.25, true)
	phase(true, 1.25/4, true)
	tr.SetNudge(0.1)
	phase(false, 0, true)
	tr.SetNudge(0)

	if !tr.Feed(packetFrom(2, 120, 1)) {
		t.Fatal("not heard")
	}
	now += 0.25
	phase(false, 0.5, true) // a deck wins
	if _, _, ok := tr.Tapped(); ok {
		t.Fatal("the tap counts while a deck plays")
	}
	now += noBeatAfter
	if bpm, _, ok := tr.Tapped(); !ok || bpm != 150 {
		t.Fatal("the tap should be back once the deck is silent")
	}
	if heard, _, _ := tr.Heard(); heard {
		t.Fatal("a tap isn't a deck")
	}
	tr.Tap(0, 0)
	phase(false, 0, false)
}
