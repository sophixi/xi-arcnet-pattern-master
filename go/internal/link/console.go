package link

import (
	"reflect"
	"regexp"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

// stageArea is how XI Booking tells which areas are the stage (its src/lib/lighting-starters.ts stagePart).
var stageArea = regexp.MustCompile(`(?i)\bfront\b|\bkey lights?\b|\bstage\b`)

// stepAside stops sending to the stage's boxes while a console is on the network, and starts again when it's gone.
// Looks, cues and scene changes carry on meanwhile, so the stage comes back to whatever is on by then. Nothing here
// needs the internet.
func (l *Link) stepAside() {
	ports := map[string][]int{}
	for i := range l.eng.Cfg.Zones {
		if z := &l.eng.Cfg.Zones[i]; z.Enabled && z.Problem() == "" && stageArea.MatchString(z.Area) {
			ports[z.IP] = append(ports[z.IP], engine.Universes(z)...)
		}
	}
	l.boxes.Stage(ports)
	now := l.boxes.Consoles()
	away := map[string]bool{}
	for _, c := range now {
		for _, ip := range c.Boxes {
			away[ip] = true
		}
	}
	if !l.boxes.Settled() {
		for ip := range ports {
			away[ip] = true
		}
	}
	l.eng.Away = away
	if !reflect.DeepEqual(now, l.consoles) {
		l.consoles = now
		l.dirty, l.nextStatus = true, 0 // people see at once who has the stage
	}
}

// consoleGone is someone in XI Booking saying the console is unplugged.
func (l *Link) consoleGone(s *State) {
	if id := s.ConsoleGone.id(); id != "" && id != l.goneDone {
		l.goneDone = id
		l.boxes.TakeBack()
		l.stepAside()
	}
}

// Console says in words who has the stage, "" = we do.
func (l *Link) Console() string {
	switch {
	case len(l.consoles) == 0:
		return ""
	case l.consoles[0].Name != "":
		return l.consoles[0].Name
	case l.consoles[0].IP != "":
		return "The console at " + l.consoles[0].IP
	}
	return "Another console"
}
