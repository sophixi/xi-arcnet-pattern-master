// Package beat hears the DJ booth's beat over Pioneer Pro DJ Link and works out the pulse. It is xi_beat.py in Go, plus
// Ableton Link (ableton.go), which only this version has.
//
// CDJs send a packet on UDP port 50001 at the start of every beat: the track's BPM, the pitch fader and the beat's place
// in the bar (layout from Deep Symmetry's Beat Link). Hearing beats takes only listening;
// Booth joins the DJ's network, for song light shows.
package beat

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	port          = 50001
	noBeatAfter   = 4.0   // seconds without a beat: lights hold at Highest
	switchAfter   = 2.0   // the followed deck silent this long: follow whichever plays next
	MotionBPM     = 120.0 // patterns locked to the beat move at their normal speed at this tempo
	pulseFade     = 0.7   // the fade from Highest to Lowest takes this much of the beat (or bar)
	neutralPitch  = 0x100000
	flashingDepth = 70 // a pulse on every beat deeper than this counts as flashing
	retryAfter    = 10 * time.Second
)

// Settings is Beat sync: brightness goes from High on the beat down to Low, in percent, once a beat or once a bar.
type Settings struct {
	On    bool     `json:"on"`
	Low   int      `json:"low"`
	High  int      `json:"high"`
	Bar   bool     `json:"bar"`
	Areas []string `json:"areas"` // empty = everywhere
}

// Default is Beat sync switched off.
func Default() Settings { return Settings{Low: 30, High: 100, Areas: []string{}} }

// Parse has the same rules as XI Booking's normalizeBeat.
func Parse(f map[string]any) Settings {
	s := Default()
	s.On, _ = f["on"].(bool)
	s.Bar, _ = f["bar"].(bool)
	percent := func(key string, def float64) (int, bool) {
		v, there := f[key]
		n, ok := v.(float64)
		if !there {
			n, ok = def, true
		}
		return int(math.RoundToEven(max(0, min(100, n)))), ok
	}
	low, ok1 := percent("low", 30)
	high, ok2 := percent("high", 100)
	if ok1 && ok2 {
		s.Low, s.High = min(low, high), max(low, high)
	}
	list, _ := f["areas"].([]any)
	for _, a := range list {
		name, _ := a.(string)
		if r := []rune(strings.TrimSpace(name)); len(r) > 0 && len(s.Areas) < 30 {
			if name = string(r[:min(len(r), 40)]); !slices.Contains(s.Areas, name) {
				s.Areas = append(s.Areas, name)
			}
		}
	}
	return s
}

// In says whether an area pulses.
func (s *Settings) In(area string) bool {
	return s.On && (len(s.Areas) == 0 || slices.Contains(s.Areas, area))
}

// Flashes is a deep pulse on every beat (the same rule as XI Booking's isFlashingBeat).
func (s *Settings) Flashes() bool { return s != nil && s.On && !s.Bar && s.High-s.Low > flashingDepth }

// Level is the brightness 0-1 at a moment of the beat: Highest on it, then an eased fade to Lowest. ok false = no beat.
func (s *Settings) Level(phase float64, ok bool) float64 {
	low, high := float64(s.Low)/100, float64(s.High)/100
	if !ok {
		return high
	}
	p := min(1, max(0, phase)/pulseFade)
	return high - (high-low)*(1-(1-p)*(1-p))
}

type packet struct {
	device, beat int
	bpm          float64
}

func parse(b []byte) (packet, bool) {
	if len(b) < 96 || !bytes.HasPrefix(b, []byte("Qspt1WmJOL")) || b[0x0a] != 0x28 {
		return packet{}, false
	}
	pitch := int(b[0x55])<<16 | int(b[0x56])<<8 | int(b[0x57])
	p := packet{int(b[0x21]), int(b[0x5c]), float64(binary.BigEndian.Uint16(b[0x5a:])) / 100 * float64(pitch) / neutralPitch}
	if p.beat < 1 || p.beat > 4 {
		p.beat = 1
	}
	return p, p.bpm >= 20 && p.bpm <= 400
}

// Tracker follows the first deck that plays until it's been silent a while. Clock is in seconds.
type Tracker struct {
	Clock func() float64
	Also  func([]byte) // gets every packet too, nil = nobody

	mu      sync.Mutex
	nudge   float64 // seconds; more than 0 = lights later
	last    packet
	at      float64
	count   int     // beats heard so far, from any deck
	tap     float64 // the tempo tapped on a phone, 0 = none
	tapAt   float64 // when one of its beats fell
	problem string
	ableton ableton
	onLink  bool // a performer's Ableton is followed, not a deck
}

// NewTracker starts with nothing heard.
func NewTracker() *Tracker {
	start := time.Now()
	return &Tracker{Clock: func() float64 { return time.Since(start).Seconds() }}
}

// SetNudge moves the flash later (more than 0) or earlier, in seconds.
func (t *Tracker) SetNudge(s float64) { t.mu.Lock(); t.nudge = s; t.mu.Unlock() }

// Feed takes one packet; false = not a beat to follow.
func (t *Tracker) Feed(b []byte) bool {
	p, ok := parse(b)
	if !ok || p.device == 0 || p.device > 16 { // mixers and computers aren't players
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.Clock()
	if t.count > 0 && p.device != t.last.device && now-t.at < switchAfter {
		return false
	}
	t.last, t.at = p, now
	t.count++
	return true
}

// Tap sets the tempo tapped on a phone, for lights that aren't following a deck; at is when one of its beats fell. 0 = none.
func (t *Tracker) Tap(bpm, at float64) { t.mu.Lock(); t.tap, t.tapAt = bpm, at; t.mu.Unlock() }

// Tapped is the tapped tempo and how many of its beats have passed, ok false when there is none.
func (t *Tracker) Tapped() (bpm, beats float64, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tap <= 0 {
		return 0, 0, false
	}
	return t.tap, t.tapped(), true
}

func (t *Tracker) tapped() float64 { return (t.Clock() - t.nudge - t.tapAt) * t.tap / 60 }

func (t *Tracker) playing() bool { return t.count > 0 && t.Clock()-t.at < noBeatAfter }

// link is the Ableton session to follow now, nil = a deck, a tap or nothing. When both play, whoever was first keeps the
// lights until they stop. A laptop that doesn't say whether it plays never takes them from a deck.
func (t *Tracker) link() *session {
	now := t.Clock()
	s, says := t.ableton.current(now)
	deck := t.count > 0 && now-t.at < switchAfter
	t.onLink = says != linkSilent && (!deck || says == linkPlaying && t.onLink)
	if !t.onLink {
		return nil
	}
	return s
}

// place is how many beats from the last one heard, and how far through that beat. Nudged later, the lights are still
// finishing the beat before (-1) when a new one is heard; nudged earlier, they start the next (+1) just before it.
func (t *Tracker) place() (k, frac float64, ok bool) {
	now := t.Clock()
	if t.count == 0 || now-t.at >= noBeatAfter {
		return 0, 0, false
	}
	interval := 60 / t.last.bpm
	since := (now - t.nudge - t.at) / interval
	if since < 0 {
		if t.count > 1 {
			return -1, max(0, 1+since), true
		}
		return 0, 0, true
	}
	if lead := max(0, -t.nudge) / interval; lead > 0 && since >= 1 && since <= 1+lead {
		return 1, min(1, since-1), true
	}
	return 0, min(1, since), true
}

// Phase is 0 on the beat (or the bar's first beat) to 1 at the next, heard or tapped. ok false = no beat for a while.
func (t *Tracker) Phase(bar bool) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.link(); s != nil {
		beats := s.beats(t.Clock() - t.nudge)
		if bar {
			beats /= barBeats
		}
		return beats - math.Floor(beats), true
	}
	k, frac, ok := t.place()
	if !ok && t.tap > 0 {
		beats := t.tapped()
		if bar { // the tapped beat counts as a bar's first
			beats /= 4
		}
		return beats - math.Floor(beats), true
	}
	if !ok || !bar {
		return frac, ok
	}
	pos := float64(t.last.beat-1) + k + frac
	if k != 0 {
		pos = math.Mod(pos+4, 4)
	}
	return min(1, pos/4), true
}

// Beats is a clock for patterns: beats heard, plus an eased push through the current one, so motion surges on every beat.
func (t *Tracker) Beats() (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	whole, frac, ok := 0.0, 0.0, true
	if s := t.link(); s != nil {
		beats := s.beats(t.Clock() - t.nudge)
		whole = math.Floor(beats)
		frac = beats - whole
	} else {
		whole, frac, ok = t.place()
		whole += float64(t.count - 1)
	}
	rest := 1 - frac
	return whole + 1 - rest*rest*rest, ok
}

// Heard says whether a deck or Ableton is followed, its tempo and which deck it is, 0 = Ableton.
func (t *Tracker) Heard() (heard bool, bpm float64, deck int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.link(); s != nil {
		return true, math.Round(600e6/s.perBeat) / 10, 0
	}
	if !t.playing() {
		return false, 0, 0
	}
	return true, math.Round(t.last.bpm*10) / 10, t.last.device
}

// Performing says whether music surely plays. A laptop left open with Link on isn't a reason to hold up an update.
func (t *Tracker) Performing() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, says := t.ableton.current(t.Clock())
	return says == linkPlaying || t.playing()
}

// Problem says why the DJ booth can't be heard, "" when it can.
func (t *Tracker) Problem() string { t.mu.Lock(); defer t.mu.Unlock(); return t.problem }

// Listen hears the DJ booth until stop closes. When the port is taken (rekordbox on this PC) the lights simply don't
// pulse, and it tries again every few seconds.
func (t *Tracker) Listen(stop <-chan struct{}) {
	for {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
		t.mu.Lock()
		t.problem = ""
		if err != nil {
			t.problem = fmt.Sprintf("Can't listen for the DJ booth: another program (usually rekordbox) is holding port %d. (%v)", port, err)
		}
		t.mu.Unlock()
		if err == nil {
			t.hear(conn, stop)
		}
		select {
		case <-stop:
			return
		case <-time.After(retryAfter):
		}
	}
}

func (t *Tracker) hear(conn *net.UDPConn, stop <-chan struct{}) {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-stop:
		case <-done:
		}
		conn.Close()
	}()
	buf := make([]byte, 2048)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		t.Feed(buf[:n])
		if t.Also != nil {
			t.Also(buf[:n])
		}
	}
}
