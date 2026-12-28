package beat

import (
	"encoding/binary"
	"math"
	"net/netip"
	"testing"
)

// stage is a pretend network: laptops, and our clock.
type stage struct {
	*testing.T
	tr  *Tracker
	now float64
}

func newStage(t *testing.T) *stage {
	s := &stage{T: t, tr: NewTracker(), now: 100}
	s.tr.Clock = func() float64 { return s.now }
	return s
}

// live is one laptop. Its session's clock is `ahead` seconds before ours.
type live struct {
	id, session byte
	ahead       float64
	bpm         float64
	beat, at    float64 // at this second of the session's clock it was that beat
	playing     bool
	playingAt   float64
}

var home = netip.MustParseAddr("10.0.0.7")

func entry(b []byte, key string, v ...byte) []byte {
	b = binary.BigEndian.AppendUint32(append(b, key...), uint32(len(v)))
	return append(b, v...)
}

func whole(b []byte, seconds float64) []byte {
	return binary.BigEndian.AppendUint64(b, uint64(int64(math.Round(seconds*1e6))))
}

func (l live) hello(kind byte) []byte {
	b := append([]byte("_asdp_v\x01"), kind, 5, 0, 0, l.id, 0, 0, 0, 0, 0, 0, 0)
	b = entry(b, "tmln", whole(whole(whole(nil, 60/l.bpm), l.beat), l.at)...)
	b = entry(b, "sess", l.session, 0, 0, 0, 0, 0, 0, 0)
	playing := byte(0)
	if l.playing {
		playing = 1
	}
	b = entry(b, "stst", whole(whole([]byte{playing}, 0), l.playingAt)...)
	return entry(b, "mep4", 10, 0, 0, 7, 0x30, l.id)
}

// say has the laptop heard, and its clock asked about when that's due.
func (s *stage) say(l live) {
	s.Helper()
	s.tr.hearLaptop(l.hello(1), home)
	s.answer(l, 0.001, 0.001)
}

func (s *stage) answer(l live, there, back float64) {
	to, question := s.tr.ask()
	if len(to) == 0 {
		return
	}
	shows := s.now + there + l.ahead
	s.now += there + back
	b := entry([]byte("_link_v\x01\x02"), "sess", l.session, 0, 0, 0, 0, 0, 0, 0)
	s.tr.hearClock(append(entry(b, "__gt", whole(nil, shows)...), question[9:]...))
}

func (s *stage) heard(want bool, bpm float64, deck int) {
	s.Helper()
	if h, b, d := s.tr.Heard(); h != want || b != bpm || d != deck {
		s.Fatalf("heard %v %v deck %v, want %v %v deck %v", h, b, d, want, bpm, deck)
	}
}

func (s *stage) onBeat(bar bool, want float64) {
	s.Helper()
	got, ok := s.tr.Phase(bar)
	if d := math.Abs(got - want); !ok || min(d, 1-d) > 1e-4 {
		s.Fatalf("phase %v %v, want %v", got, ok, want)
	}
}

func TestAbleton(t *testing.T) {
	s := newStage(t)
	l := live{id: 1, session: 9, ahead: 5000, bpm: 120, beat: 6, at: 5100} // beat 6 at our 100
	s.tr.hearLaptop(l.hello(1), home)
	s.heard(false, 0, 0) // its clock isn't known yet
	s.say(l)
	s.heard(true, 120, 0)
	s.now = 100.75 // beat 7.5
	s.onBeat(false, 0.5)
	s.onBeat(true, 3.5/4)
	if b, ok := s.tr.Beats(); !ok || math.Abs(b-(7+1-0.125)) > 1e-3 {
		t.Fatal("beats", b, ok)
	}
	s.tr.SetNudge(0.25)
	s.onBeat(false, 0)
	s.tr.SetNudge(0)

	// a new tempo from beat 8 on; an older packet doesn't bring the old one back
	s.now = 101
	fast := l
	fast.bpm, fast.beat, fast.at = 150, 8, 5101
	s.say(fast)
	s.say(l)
	s.heard(true, 150, 0)
	s.now = 101.2
	s.onBeat(false, 0.5)

	s.tr.Tap(90, 0) // a tap waits
	s.onBeat(false, 0.5)
	s.tr.Tap(0, 0)

	s.now += linkKeep // it went without a word
	s.heard(false, 0, 0)
	if _, ok := s.tr.Phase(false); ok {
		t.Fatal("still a beat")
	}
	s.say(l)
	s.heard(true, 120, 0)
	s.tr.hearLaptop(l.hello(3), home) // or said goodbye
	s.heard(false, 0, 0)
}

func TestAbletonStartStop(t *testing.T) {
	s := newStage(t)
	l := live{id: 1, session: 9, ahead: 50, bpm: 120, at: 150}
	s.say(l)
	if s.tr.Performing() {
		t.Fatal("nobody said it plays")
	}
	l.playing, l.playingAt = true, 152 // Play pressed: it starts on the next bar, our 102
	s.say(l)
	s.heard(false, 0, 0)
	s.now = 102.1
	s.say(l)
	s.heard(true, 120, 0)
	if !s.tr.Performing() {
		t.Fatal("it plays")
	}
	l.playing, l.playingAt = false, 154
	s.say(l)
	s.heard(true, 120, 0)
	s.now = 104.1
	s.say(l)
	s.heard(false, 0, 0)
}

func TestAbletonAndDecks(t *testing.T) {
	s := newStage(t)
	deck := func() { s.now += 0.5; s.tr.Feed(packetFrom(2, 128, 1)) }
	l := live{id: 1, session: 9, ahead: 50, bpm: 100, at: 150}
	s.say(l)
	s.heard(true, 100, 0)
	deck() // a laptop that doesn't say whether it plays gives way
	s.heard(true, 128, 2)
	l.playing, l.playingAt = true, 150
	s.say(l) // and doesn't take them from a DJ who's playing
	s.heard(true, 128, 2)
	s.now += switchAfter
	s.say(l)
	s.heard(true, 100, 0)
	deck() // a DJ trying a track during the band's set
	s.say(l)
	s.heard(true, 100, 0)
	l.playing, l.playingAt = false, s.now+l.ahead-0.1
	s.say(l)
	s.heard(true, 128, 2)
}

func TestAbletonSessions(t *testing.T) {
	s := newStage(t)
	a, b := live{id: 1, session: 9, bpm: 100, at: 100}, live{id: 2, session: 8, bpm: 130, at: 100}
	s.say(a)
	s.heard(true, 100, 0)
	for range 3 {
		s.tr.hearLaptop(b.hello(1), home)
		to, _ := s.tr.ask()
		for range to {
			s.answer(b, 0.001, 0.001)
		}
		s.now += 0.1
	}
	s.heard(true, 100, 0) // the first keeps the lights
	b.playing, b.playingAt = true, 100
	for range 20 {
		s.say(b)
		s.now += 0.1
	}
	s.heard(true, 130, 0) // until another says it plays
}

func TestAbletonClock(t *testing.T) {
	s := newStage(t)
	l := live{id: 1, session: 9, ahead: 50, bpm: 120, at: 150}
	s.say(l)
	for range 60 { // slow answers over a busy Wi-Fi don't move the beat
		s.now += 0.6
		s.tr.hearLaptop(l.hello(1), home)
		s.answer(l, 0.002, 0.080)
	}
	at := (s.now - 100) * 2
	if got, _ := s.tr.Phase(false); math.Abs(got-(at-math.Floor(at))) > 0.1 {
		t.Fatal("far off", got, at)
	}
	l.ahead += 3.1 // the laptop slept
	s.now += 1
	s.say(l)
	at = (s.now + 3.1 - 100) * 2
	s.onBeat(false, at-math.Floor(at))
}

func TestAbletonNonsense(t *testing.T) {
	s := newStage(t)
	good := live{id: 1, session: 9, bpm: 120, at: 100}
	s.tr.hearLaptop(good.hello(1), netip.MustParseAddr("10.0.0.8")) // asks us to bother someone else
	s.tr.hearLaptop(live{id: 1, session: 9, bpm: 5}.hello(1), home)
	s.tr.hearLaptop(live{id: 1, session: 9, bpm: math.Inf(1)}.hello(1), home)
	for n := range good.hello(1) { // cut short
		s.tr.hearLaptop(good.hello(1)[:n], home)
		s.tr.hearClock([]byte("_link_v\x01\x02sess\xff\xff\xff\xff")[:min(n, 17)])
	}
	if to, _ := s.tr.ask(); len(to) != 0 {
		t.Fatal("asked", to)
	}
	for i := range 255 {
		s.tr.hearLaptop(live{id: byte(i), session: byte(i + 1), bpm: 120}.hello(1), home)
	}
	if n := len(s.tr.ableton.laptops); n != linkMax {
		t.Fatal(n, "laptops kept")
	}
}
