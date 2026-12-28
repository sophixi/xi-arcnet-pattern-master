package beat

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"sync"
	"unicode/utf16"
)

const (
	pausedFor  = 1.0  // seconds a player may stand still (a scratch, a cue) before its song is over
	deckGone   = 3.0  // seconds without a word from a player: it's off
	nearBeat   = 0.06 // seconds around a beat in which a status report may still have the number of the beat before
	maxPlayers = 6    // devices numbered higher are mixers and computers
)

// Slot is a place a track is played from: a stick in one of the players.
type Slot struct {
	Player, Slot int
}

// Stick is what a player says about the stick in a slot.
type Stick struct {
	Name, CreatedAt string
}

// Playing is the song that leads: the one the lights should follow.
type Playing struct {
	Deck  int
	From  Slot
	Track uint32  // its rekordbox id on that stick
	Plus  bool    // Track is the id in the stick's newer library (Device Library Plus): another count, not to be mixed up
	Beat  float64 // where it is, counted from 0
	BPM   float64 // of the track itself, without the pitch fader
}

// Player is one of the DJ's players, for the report.
type Player struct {
	Deck     int    `json:"deck"`
	Model    string `json:"model"`
	Firmware string `json:"firmware"`
}

// plusModel is the player that gives a track's id in the newer library (as Beat Link has it). Of the others that do, the
// OPUS-QUAD and XDJ-AZ, none is joined.
const plusModel = "CDJ-3000X"

// deck is one player. A player says about five times a second which track it has and which beat it's on, and sends a
// packet exactly on every beat. Together they say where the song is to a few milliseconds.
type deck struct {
	model, firmware  string
	from             Slot
	track            uint32
	bpm, speed       float64
	playing          bool
	master, onAir    bool
	heard, movedAt   float64 // when it last said anything, and last played
	beatAt           float64 // when its last beat packet came
	beats            bool    // one has come since the track was loaded
	number, numberAt float64 // which beat fell when. numberAt < 0 = not known yet
}

// at is the beat it's on now.
func (d *deck) at(now float64) float64 {
	return d.number + max(0, now-d.numberAt)*d.bpm*d.speed/60
}

// Decks follows what every player has loaded.
type Decks struct {
	Clock func() float64

	mu     sync.Mutex
	decks  map[int]*deck
	sticks map[Slot]Stick
	lead   int
}

// NewDecks starts with nobody there.
func NewDecks(clock func() float64) *Decks {
	return &Decks{Clock: clock, decks: map[int]*deck{}, sticks: map[Slot]Stick{}}
}

// Forget is for when nobody listens any more.
func (d *Decks) Forget() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lead = 0
	clear(d.decks)
	clear(d.sticks)
}

// Beat takes a beat packet (port 50001).
func (d *Decks) Beat(b []byte) {
	p, ok := parse(b)
	if !ok {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	k := d.decks[p.device]
	if k == nil {
		return
	}
	now := d.Clock()
	if k.numberAt >= 0 {
		k.number, k.numberAt = math.Round(k.at(now)), now
	}
	k.beatAt, k.beats = now, true
}

// Status takes a player's report (port 50002). The places in it come from Deep Symmetry's DJ Link Ecosystem Analysis.
func (d *Decks) Status(b []byte) {
	if len(b) < 0xcc || !bytes.HasPrefix(b, []byte("Qspt1WmJOL")) || b[0x0a] != 0x0a {
		return
	}
	n := int(b[0x21])
	if n < 1 || n > maxPlayers {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.Clock()
	k := d.decks[n]
	from, track := Slot{int(b[0x28]), int(b[0x29])}, binary.BigEndian.Uint32(b[0x2c:])
	if k == nil || k.from != from || k.track != track {
		k = &deck{from: from, track: track, numberAt: -1, movedAt: math.Inf(-1)}
		d.decks[n] = k
	}
	k.model, k.firmware = nameIn(b, 1), printable(b[0x7c:0x80])
	if b[0x2a] != 1 { // not from a rekordbox library: its id means nothing
		k.track = 0
	}
	flags := b[0x89]
	k.playing = flags&0x40 != 0
	if len(b) < 0xd4 { // older players don't have that flag
		k.playing = b[0x7b] == 3 || b[0x7b] == 4
	}
	k.master, k.onAir = flags&0x20 != 0, flags&0x08 != 0
	k.heard = now
	speed := float64(int(b[0x8d])<<16|int(b[0x8e])<<8|int(b[0x8f])) / neutralPitch
	bpm := float64(binary.BigEndian.Uint16(b[0x92:])) / 100
	if bpm > 600 { // 0xffff = none
		bpm = 0
	}
	if k.numberAt >= 0 { // carry on from where it is at the new speed
		k.number, k.numberAt = k.at(now), now
	}
	k.bpm, k.speed = bpm, speed
	beat := binary.BigEndian.Uint32(b[0xa0:])
	if bpm == 0 || beat == 0 || beat == math.MaxUint32 {
		k.numberAt = -1
		return
	}
	if !k.playing || speed == 0 { // it stays where it is, for a moment (pausedFor)
		k.speed = 0
		return
	}
	k.movedAt = now
	// The number is of the beat that fell last. Its packet said when, unless this report is from right around a beat:
	// then it can be the one before or after, and the next report will do.
	since, every := now-k.beatAt, 60/(bpm*speed)
	if !k.beats || since < nearBeat || since > every-nearBeat {
		return
	}
	at := float64(beat - 1)
	if k.numberAt < 0 || math.Abs(k.at(now)-(at+since/every)) > 0.5 { // new, or it jumped (a loop, a hot cue)
		k.number, k.numberAt = at, k.beatAt
	}
}

// Media takes a player's answer about a stick (port 50002).
func (d *Decks) Media(b []byte) {
	if len(b) < 0xc0 || !bytes.HasPrefix(b, []byte("Qspt1WmJOL")) || b[0x0a] != 0x06 {
		return
	}
	s := Stick{wide(b[0x2c:0x6c]), wide(b[0x6c:0x84])}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sticks[Slot{int(b[0x27]), int(b[0x2b])}] = s
}

// wide is UTF-16 text up to its end.
func wide(b []byte) string {
	var u []uint16
	for i := 0; i+1 < len(b); i += 2 {
		c := binary.BigEndian.Uint16(b[i:])
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return strings.TrimSpace(string(utf16.Decode(u)))
}

// Players is every player that says what it's doing.
func (d *Decks) Players() []Player {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tidy()
	out := []Player{}
	for n := 1; n <= maxPlayers; n++ {
		if k := d.decks[n]; k != nil {
			out = append(out, Player{n, k.model, k.firmware})
		}
	}
	return out
}

// Stick is what's known about a slot.
func (d *Decks) Stick(s Slot) (Stick, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	k, ok := d.sticks[s]
	return k, ok
}

// Slots is every stick a track is loaded from, to ask about. They're asked about again and again: someone can change a
// stick at any time.
func (d *Decks) Slots() []Slot {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tidy()
	seen := map[Slot]bool{}
	var out []Slot
	for _, k := range d.decks {
		if k.track != 0 && k.from.Player > 0 && !seen[k.from] {
			seen[k.from] = true
			out = append(out, k.from)
		}
	}
	return out
}

func (d *Decks) tidy() {
	now := d.Clock()
	for n, k := range d.decks {
		if now-k.heard > deckGone {
			delete(d.decks, n)
		}
	}
}

// Lead is the song to follow. Of the players that play and can be heard in the room (their fader is up, when the mixer
// says so) it's the tempo master, else the one followed so far. ok false = none, or it isn't known yet where it is.
func (d *Decks) Lead(nudge float64) (p Playing, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tidy()
	now := d.Clock()
	anyOnAir := false
	for _, k := range d.decks {
		anyOnAir = anyOnAir || k.onAir
	}
	best, points := 0, -1
	for n := 1; n <= maxPlayers; n++ {
		k := d.decks[n]
		if k == nil || now-k.movedAt > pausedFor || anyOnAir && !k.onAir {
			continue
		}
		score := 0
		if n == d.lead {
			score++
		}
		if k.master {
			score += 2
		}
		if score > points {
			best, points = n, score
		}
	}
	d.lead = best
	k := d.decks[best]
	if k == nil || k.track == 0 || k.numberAt < 0 {
		return p, false
	}
	return Playing{best, k.from, k.track, strings.EqualFold(k.model, plusModel), max(0, k.at(now-nudge)), k.bpm}, true
}
