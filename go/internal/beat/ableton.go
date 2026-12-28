package beat

import (
	"bytes"
	"encoding/binary"
	"errors"
	"log"
	"math"
	"net"
	"net/netip"
	"time"
)

// Ableton Link: Ableton Live and many music apps share a tempo and a beat over the network. Every laptop in a Link
// session says so a few times a second to a multicast address, and answers when asked what the session's clock shows.
// This only listens and asks. It never joins a session, so it can't change a performer's tempo and Live doesn't count it.
//
// Two of the session's numbers matter: its timeline (at this moment of the shared clock it was this beat, and a beat
// lasts so long) and, when the performer has Start Stop Sync on, whether the music plays.

const (
	linkPort      = 20808
	linkKeep      = 5.0 // seconds a laptop counts after it was last heard
	linkMax       = 64  // laptops kept
	linkSamples   = 32  // answers about the shared clock kept
	linkFirst     = 8   // questions asked quickly at first
	linkTick      = 50 * time.Millisecond
	linkAskEvery  = 0.5 // seconds, after that
	linkJump      = 0.01
	linkInterface = 5 * time.Second // how often to look for new network ports
	linkRejoin    = 60 * time.Second
	barBeats      = 4
)

var (
	linkGroup = net.IPv4(224, 76, 78, 75)
	linkHello = []byte("_asdp_v\x01")
	linkClock = []byte("_link_v\x01")
)

type linkID [8]byte

type laptop struct {
	session linkID
	addr    netip.AddrPort // where it answers questions about the clock
	until   float64
}

type sample struct{ offset, trip float64 }

// session is the laptops that play together. Its clock runs in microseconds.
type session struct {
	perBeat   float64 // microseconds
	beat, at  int64   // millionths of a beat, and the moment it was that beat
	playing   bool
	playingAt int64 // when that began, 0 = Start Stop Sync is off, so nobody knows
	samples   []sample
	offset    float64 // microseconds from our clock to the session's
	asked     int
	nextAsk   float64
}

type ableton struct {
	laptops  map[linkID]laptop
	sessions map[linkID]*session
	follow   linkID
}

// How much a session has to say about the music.
const (
	linkSilent  = iota // none, stopped, or its clock isn't known yet
	linkUnknown        // a tempo, but not whether anything plays
	linkPlaying
)

// fields calls f for every entry of a Link packet.
func fields(b []byte, f func(key string, v []byte)) {
	for len(b) >= 8 {
		n := binary.BigEndian.Uint32(b[4:])
		if uint64(n) > uint64(len(b)-8) {
			return
		}
		f(string(b[:4]), b[8:8+n])
		b = b[8+n:]
	}
}

func number(b []byte) int64 { return int64(binary.BigEndian.Uint64(b)) }

// hearLaptop takes what a laptop at `from` says about itself and its session.
func (t *Tracker) hearLaptop(b []byte, from netip.Addr) {
	if len(b) < 20 || !bytes.HasPrefix(b, linkHello) || b[10] != 0 || b[11] != 0 { // another group
		return
	}
	id := linkID(b[12:20])
	t.mu.Lock()
	defer t.mu.Unlock()
	a, now := &t.ableton, t.Clock()
	if b[8] == 3 { // it says goodbye
		delete(a.laptops, id)
		a.tidy(now)
		return
	}
	if b[8] != 1 && b[8] != 2 {
		return
	}
	l := laptop{until: now + linkKeep}
	var s session
	fields(b[20:], func(key string, v []byte) {
		switch {
		case key == "sess" && len(v) == 8:
			l.session = linkID(v)
		case key == "tmln" && len(v) == 24:
			s.perBeat, s.beat, s.at = float64(number(v)), number(v[8:]), number(v[16:])
		case key == "stst" && len(v) == 17:
			s.playing, s.playingAt = v[0] != 0, number(v[9:])
		case key == "mep4" && len(v) == 6:
			l.addr = netip.AddrPortFrom(netip.AddrFrom4([4]byte(v)), binary.BigEndian.Uint16(v[4:]))
		}
	})
	// it can only have itself asked, not someone else
	if l.session == (linkID{}) || l.addr.Addr() != from.Unmap() || l.addr.Port() == 0 || s.perBeat < 60e6/999 || s.perBeat > 60e6/20 {
		return
	}
	if _, known := a.laptops[id]; !known && len(a.laptops) >= linkMax {
		return
	}
	if a.laptops == nil {
		a.laptops, a.sessions = map[linkID]laptop{}, map[linkID]*session{}
	}
	a.laptops[id] = l
	if was := a.sessions[l.session]; was == nil {
		a.sessions[l.session] = &s
	} else {
		if s.beat > was.beat { // how Link itself tells which tempo change is the last one
			was.perBeat, was.beat, was.at = s.perBeat, s.beat, s.at
		}
		if s.playingAt > was.playingAt {
			was.playing, was.playingAt = s.playing, s.playingAt
		}
	}
	a.tidy(now)
}

// tidy forgets who left.
func (a *ableton) tidy(now float64) {
	here := map[linkID]bool{}
	for id, l := range a.laptops {
		if now >= l.until {
			delete(a.laptops, id)
			continue
		}
		here[l.session] = true
	}
	for id := range a.sessions {
		if !here[id] {
			delete(a.sessions, id)
		}
	}
}

// says is how much the session has to say now.
func (s *session) says(now float64) int {
	switch {
	case s == nil || len(s.samples) == 0:
		return linkSilent
	case s.playingAt == 0:
		return linkUnknown
	case s.playing == (now*1e6+s.offset >= float64(s.playingAt)): // a start or stop may be set for the next bar
		return linkPlaying
	}
	return linkSilent
}

// beats is the session's beat at a moment of our clock. Its bars begin at every fourth.
func (s *session) beats(at float64) float64 {
	return float64(s.beat)/1e6 + (at*1e6+s.offset-float64(s.at))/s.perBeat
}

// current is the session to follow: the same one until it has nothing to say or another has more.
func (a *ableton) current(now float64) (*session, int) {
	a.tidy(now)
	best := a.sessions[a.follow]
	says := best.says(now)
	for id, s := range a.sessions {
		if n := s.says(now); n > says {
			best, says, a.follow = s, n, id
		}
	}
	return best, says
}

// ask lists the questions due now: one laptop of every session, what its shared clock shows.
func (t *Tracker) ask() (to []netip.AddrPort, question []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, now := &t.ableton, t.Clock()
	a.tidy(now)
	for _, l := range a.laptops {
		s := a.sessions[l.session]
		if now < s.nextAsk {
			continue
		}
		if s.asked++; s.asked >= linkFirst {
			s.nextAsk = now + linkAskEvery
		} else {
			s.nextAsk = now + linkTick.Seconds()/2
		}
		to = append(to, l.addr)
	}
	question = append(append([]byte{}, linkClock...), 1)
	question = append(question, "__ht\x00\x00\x00\x08"...)
	return to, binary.BigEndian.AppendUint64(question, uint64(int64(now*1e6)))
}

// hearClock takes an answer. The one that came back fastest is the most exact.
func (t *Tracker) hearClock(b []byte) {
	if len(b) < 9 || !bytes.HasPrefix(b, linkClock) || b[8] != 2 {
		return
	}
	var id linkID
	var asked, shows int64
	got := 0
	fields(b[9:], func(key string, v []byte) {
		if len(v) != 8 {
			return
		}
		switch key {
		case "sess":
			id = linkID(v)
		case "__ht":
			asked = number(v)
		case "__gt":
			shows = number(v)
		default:
			return
		}
		got++
	})
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.Clock() * 1e6
	s := t.ableton.sessions[id]
	trip := now - float64(asked)
	if s == nil || got != 3 || trip < 0 || trip > 1e6 {
		return
	}
	n := sample{float64(shows) - (now+float64(asked))/2, trip}
	best := n
	for _, old := range s.samples {
		// further apart than both can be wrong: the laptop slept or its clock was set
		if math.Abs(n.offset-old.offset) > (n.trip+old.trip)/2+linkJump*1e6 {
			s.samples, best = nil, n
			break
		}
	}
	s.samples = append(s.samples[max(0, len(s.samples)-linkSamples+1):], n)
	for _, old := range s.samples {
		if old.trip < best.trip {
			best = old
		}
	}
	s.offset = best.offset
}

// ListenAbleton hears Link on every network port of this PC until stop closes.
func (t *Tracker) ListenAbleton(stop <-chan struct{}) {
	ears := map[string]*net.UDPConn{}
	var mouth *net.UDPConn
	defer func() {
		for _, c := range ears {
			c.Close()
		}
		if mouth != nil {
			mouth.Close()
		}
	}()
	tick := time.NewTicker(linkTick)
	defer tick.Stop()
	var look time.Time
	rejoin := time.Now().Add(linkRejoin)
	trouble := ""
	for {
		if now := time.Now(); now.After(look) {
			look = now.Add(linkInterface)
			if now.After(rejoin) { // with nobody there, join again: a network that was gone for a moment forgets us
				rejoin = now.Add(linkRejoin)
				if !t.laptopsHere() {
					for name, c := range ears {
						c.Close()
						delete(ears, name)
					}
				}
			}
			var err error
			if mouth == nil {
				if mouth, err = net.ListenUDP("udp4", &net.UDPAddr{}); err == nil {
					go read(mouth, func(b []byte, _ netip.Addr) { t.hearClock(b) })
				} else {
					mouth = nil
				}
			}
			if e := t.listenOnPorts(ears); e != nil {
				err = e
			}
			said := ""
			if err != nil {
				said = err.Error()
			}
			if said != trouble && said != "" {
				log.Print("Ableton can't be heard on every network port: ", said)
			}
			trouble = said
		}
		if mouth != nil {
			to, question := t.ask()
			for _, addr := range to {
				mouth.WriteToUDPAddrPort(question, addr)
			}
		}
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

func (t *Tracker) laptopsHere() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ableton.tidy(t.Clock())
	return len(t.ableton.laptops) > 0
}

// listenOnPorts keeps one ear on every network port that's up, and says what went wrong last.
func (t *Tracker) listenOnPorts(ears map[string]*net.UDPConn) error {
	ports, err := net.Interfaces()
	if err != nil {
		return err
	}
	up := map[string]bool{}
	for _, p := range ports {
		if p.Flags&net.FlagUp == 0 || p.Flags&net.FlagMulticast == 0 {
			continue
		}
		name := p.Name
		addrs, _ := p.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				name += " " + n.IP.String()
			}
		}
		if name == p.Name {
			continue // no address yet
		}
		up[name] = true
		if ears[name] != nil {
			continue
		}
		c, e := net.ListenMulticastUDP("udp4", &p, &net.UDPAddr{IP: linkGroup, Port: linkPort})
		if e != nil {
			err = e
			continue
		}
		ears[name] = c
		go read(c, t.hearLaptop)
	}
	for name, c := range ears {
		if !up[name] {
			c.Close()
			delete(ears, name)
		}
	}
	return err
}

// read hands on every packet until the connection is closed.
func read(c *net.UDPConn, f func([]byte, netip.Addr)) {
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if err == nil {
			f(buf[:n], from.Addr())
		} else if errors.Is(err, net.ErrClosed) {
			return
		} else {
			time.Sleep(linkTick) // Windows says so here when a laptop we asked is gone
		}
	}
}
