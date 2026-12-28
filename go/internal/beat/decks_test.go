package beat

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
	"unicode/utf16"
)

// player makes the packets a CDJ sends, on a clock the test moves.
type player struct {
	n       int
	track   uint32
	bpm     float64
	speed   float64
	beat    float64 // the true place in the song, from 0
	flags   byte    // on air, master
	playing bool
}

func link(kind byte, size int) []byte {
	b := make([]byte, size)
	copy(b, "Qspt1WmJOL")
	b[0x0a] = kind
	return b
}

func pitch(b []byte, at int, speed float64) {
	p := int(speed * neutralPitch)
	b[at], b[at+1], b[at+2] = byte(p>>16), byte(p>>8), byte(p)
}

func (p *player) status() []byte {
	b := link(0x0a, 0x11c)
	b[0x21], b[0x28], b[0x29], b[0x2a] = byte(p.n), 1, 3, 1
	binary.BigEndian.PutUint32(b[0x2c:], p.track)
	b[0x89] = p.flags
	if p.playing {
		b[0x89] |= 0x40
	}
	pitch(b, 0x8d, p.speed)
	binary.BigEndian.PutUint16(b[0x92:], uint16(p.bpm*100))
	binary.BigEndian.PutUint32(b[0xa0:], uint32(math.Floor(p.beat))+1)
	return b
}

func (p *player) beatPacket() []byte {
	b := link(0x28, 96)
	b[0x21] = byte(p.n)
	pitch(b, 0x55, p.speed)
	binary.BigEndian.PutUint16(b[0x5a:], uint16(p.bpm*100))
	b[0x5c] = byte(int(p.beat)%4) + 1
	return b
}

type booth struct {
	now     float64
	d       *Decks
	players []*player
	next    float64
}

// run plays for a while in steps of a millisecond. A status report lags the beat by a few, as real ones do.
func (b *booth) run(seconds float64) {
	for end := b.now + seconds; b.now < end; {
		b.now += 0.001
		for _, p := range b.players {
			if !p.playing {
				continue
			}
			before := math.Floor(p.beat)
			p.beat += 0.001 * p.bpm * p.speed / 60
			if math.Floor(p.beat) != before {
				b.d.Beat(p.beatPacket())
			}
		}
		if b.now >= b.next {
			b.next = b.now + 0.2
			for _, p := range b.players {
				b.d.Status(p.status())
			}
		}
	}
}

func newBooth(players ...*player) *booth {
	b := &booth{players: players, now: 100}
	b.d = NewDecks(func() float64 { return b.now })
	return b
}

func TestWhereASongIs(t *testing.T) {
	p := &player{n: 2, track: 77, bpm: 130, speed: 1.03, beat: 40.3, playing: true}
	b := newBooth(p)
	close := func(what string) {
		t.Helper()
		got, ok := b.d.Lead(0)
		if !ok || got.Track != 77 || got.Deck != 2 || math.Abs(got.Beat-p.beat) > 0.02 {
			t.Fatalf("%s: %+v (%v), it's at %.2f", what, got, ok, p.beat)
		}
	}
	b.run(1.5)
	close("after a start in the middle")
	b.run(30)
	close("later")
	p.speed = 0.94
	b.run(10)
	close("slower")
	p.beat = 200.5
	b.run(1.5)
	close("after a hot cue")
	p.beat -= 16
	b.run(1.5)
	close("after a loop")
	if got, _ := b.d.Lead(0.1); math.Abs(p.beat-got.Beat-0.1*130*0.94/60) > 0.02 {
		t.Error("nudged later:", got.Beat, p.beat)
	}
	p.playing = false
	b.run(0.5)
	if got, ok := b.d.Lead(0); !ok || math.Abs(got.Beat-p.beat) > 0.5 { // a stop is heard up to 0.2 seconds late
		t.Fatal("a short stop holds the place:", got, p.beat)
	}
	b.run(1)
	if _, ok := b.d.Lead(0); ok {
		t.Error("a paused song has no place to follow")
	}
	p.track, p.beat, p.playing = 77, 0, true
	b.run(1.5)
	close("started again")
	b.players = nil
	b.run(4)
	if _, ok := b.d.Lead(0); ok {
		t.Error("the player is off")
	}
}

func TestWhichDeckLeads(t *testing.T) {
	one := &player{n: 1, track: 1, bpm: 128, speed: 1, playing: true, flags: 0x20}
	two := &player{n: 2, track: 2, bpm: 128, speed: 1}
	b := newBooth(one, two)
	lead := func(what string, want uint32) {
		t.Helper()
		b.run(2)
		if got, _ := b.d.Lead(0); got.Track != want {
			t.Fatalf("%s: following track %d", what, got.Track)
		}
	}
	lead("one plays", 1)
	two.playing = true
	lead("two is being mixed in", 1)
	two.flags, one.flags = 0x20, 0
	lead("two is the master now", 2)
	one.flags = 0x08
	lead("only one's fader is up", 1)
	one.flags, one.playing = 0, false
	lead("one has stopped", 2)
}

func TestStickName(t *testing.T) {
	d := NewDecks(func() float64 { return 0 })
	b := link(0x06, 0xc0)
	b[0x27], b[0x2b] = 1, 3
	put := func(at int, s string) {
		for i, c := range utf16.Encode([]rune(s)) {
			binary.BigEndian.PutUint16(b[at+i*2:], c)
		}
	}
	put(0x2c, "XI-7F3A é")
	put(0x6c, "2026-12-28")
	d.Media(b)
	if s, ok := d.Stick(Slot{1, 3}); !ok || s != (Stick{"XI-7F3A é", "2026-12-28"}) {
		t.Error(s)
	}
	for n := range 0xc0 { // cut short anywhere, nothing breaks
		d.Media(b[:n])
		d.Status(link(0x0a, n+11))
		d.Beat(link(0x28, n+11))
	}
}

func TestSaysWhichPlayers(t *testing.T) {
	d := NewDecks(func() float64 { return 100 })
	for n, model := range []string{"CDJ-3000", "CDJ-3000X"} {
		b := (&player{n: n + 1, track: 5, bpm: 120, speed: 1, playing: true}).status()
		copy(b[0x0b:], model)
		copy(b[0x7c:], "1.83")
		d.Status(b)
	}
	if got := d.Players(); len(got) != 2 || got[0] != (Player{1, "CDJ-3000", "1.83"}) || got[1] != (Player{2, "CDJ-3000X", "1.83"}) {
		t.Error(got)
	}
	d.decks[2].numberAt, d.decks[2].master = 100, true
	if p, ok := d.Lead(0); !ok || p.Deck != 2 || !p.Plus {
		t.Error(p, ok)
	}
	d.decks[2].master, d.decks[1].master, d.decks[1].numberAt = false, true, 100
	if p, ok := d.Lead(0); !ok || p.Deck != 1 || p.Plus {
		t.Error(p, ok)
	}
}

// An updated player can be there without saying what it plays.
func TestAPlayerThatCantBeRead(t *testing.T) {
	now := time.Now()
	d := NewDecks(func() float64 { return 100 })
	v := &visit{Booth: NewBooth(d), joined: now, devices: map[int]device{2: {name: "CDJ-3000X", seen: now}}}
	if p := v.unread(now.Add(time.Second)); p != "" {
		t.Error("too soon:", p)
	}
	if v.unread(now.Add(time.Minute)) == "" {
		t.Error("no word about it")
	}
	d.Status((&player{n: 2, track: 5, bpm: 120, speed: 1}).status())
	if p := v.unread(now.Add(time.Minute)); p != "" {
		t.Error("it does say:", p)
	}
}
