package boxes

import (
	"encoding/binary"
	"slices"
	"time"
)

// A lighting console (or any other lighting program) that joins the network gets the stage to itself: two senders on
// one box make the lights flicker. It shows itself in up to four ways:
//
//   - it asks the network which boxes there are (ArtPoll), every few seconds. Nearly every console does
//   - it answers our own question and says it's a controller
//   - it broadcasts light data, which reaches this PC too
//   - a stage box says it's mixing two senders. The only sign when a console has the first two switched off and sends
//     straight to the box, and it goes away once we stop, so nothing tells when that console leaves
const (
	consoleGone = 25 * time.Second // this long without a sign and it's gone. Some ask only every 10 s
	mixedTwice  = 4 * time.Second  // a box has to say it's mixing twice, this far apart
	settle      = 4 * time.Second  // how long everyone gets to answer the first question
)

type visitor struct {
	name        string
	since, last time.Time
	ignored     bool // someone took the stage back while it was here
}

// mixing is a stage box that says it has a second sender.
type mixing struct {
	first, last time.Time
	held        bool // we stopped for it
	ignored     bool
}

// Console is who has the stage. IP is "" when only the box noticed it: then somebody has to say when it's gone.
type Console struct {
	IP    string    `json:"ip"`
	Name  string    `json:"name"`
	Boxes []string  `json:"boxes"`
	Since time.Time `json:"since"`
}

// Stage says which universes of which boxes are the stage's, as box address to universes.
func (w *Watcher) Stage(ports map[string][]int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stage = ports
	for ip := range w.mixed {
		if ports[ip] == nil {
			delete(w.mixed, ip)
		}
	}
}

// sign notes a console's own packets.
func (w *Watcher) sign(p []byte, r *reply, sender string, now time.Time) {
	if len(p) < 12 || string(p[:8]) != "Art-Net\x00" || slices.Contains(w.own, sender) {
		return
	}
	name := ""
	switch binary.LittleEndian.Uint16(p[8:]) {
	case opPoll:
		if slices.Contains(w.ips, sender) {
			return
		}
	case opPollReply:
		if r == nil || r.node || slices.Contains(w.ips, sender) {
			return
		}
		name = r.name
	case opDMX:
		// a box may send too, when a console is plugged into its DMX input: that counts when it's for the stage
		if len(p) < 18 || slices.Contains(w.ips, sender) && !w.onStage(int(p[15]&0x7F)<<8|int(p[14])) {
			return
		}
	default:
		return
	}
	v := w.visitors[sender]
	if v == nil {
		v = &visitor{since: now}
		w.visitors[sender] = v
	}
	v.last = now
	if name != "" {
		v.name = name
	}
}

func (w *Watcher) onStage(port int) bool {
	for _, ports := range w.stage {
		if slices.Contains(ports, port) {
			return true
		}
	}
	return false
}

// mix notes whether a stage box is mixing two senders. One answer covers four outputs, so an answer without it says
// nothing about the others; it wears off instead.
func (w *Watcher) mix(ip string, ports []int, now time.Time) {
	stage := w.stage[ip]
	if !slices.ContainsFunc(ports, func(p int) bool { return slices.Contains(stage, p) }) {
		return
	}
	m := w.mixed[ip]
	if m == nil {
		m = &mixing{first: now}
		w.mixed[ip] = m
		if conn := w.conn; conn != nil { // ask again soon, not at the next round
			time.AfterFunc(mixedTwice+time.Second/2, func() { w.ask(conn, ip) })
		}
	}
	m.last = now
	m.held = m.held || !m.ignored && now.Sub(m.first) >= mixedTwice
}

// Consoles is every console that has the stage now.
func (w *Watcher) Consoles() []Console {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	stage := []string{}
	for ip := range w.stage {
		stage = append(stage, ip)
	}
	slices.Sort(stage)
	out := []Console{}
	for ip, v := range w.visitors {
		if now.Sub(v.last) > consoleGone {
			delete(w.visitors, ip)
		} else if !v.ignored && len(stage) > 0 {
			out = append(out, Console{ip, v.name, stage, v.since})
		}
	}
	seen := len(out) > 0
	for ip, m := range w.mixed {
		switch {
		case seen:
			// we know who it is, and we'll see it leave
			delete(w.mixed, ip)
		case m.held:
			out = append(out, Console{"", "", []string{ip}, m.first})
		case now.Sub(m.last) > portFresh:
			delete(w.mixed, ip)
		}
	}
	slices.SortFunc(out, func(a, b Console) int { return a.Since.Compare(b.Since) })
	return out
}

// TakeBack sends to the stage again, whatever is on the network. A console that comes back later gets the stage again.
func (w *Watcher) TakeBack() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, v := range w.visitors {
		v.ignored = true
	}
	for _, m := range w.mixed {
		m.held, m.ignored, m.last = false, true, w.now() // it may start mixing again in a moment
	}
}

// Settled is false for the first seconds: a console may have the stage already, so nothing goes there yet.
func (w *Watcher) Settled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now().Sub(w.started) >= settle
}
