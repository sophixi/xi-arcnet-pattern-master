package link

import (
	"log"
	"reflect"
	"slices"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/boxes"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

const (
	setupKept  = 300 // ids of changes already made
	changeFade = 0.3 // seconds, for anything that isn't a new scene
	maxHeld    = 120.0
	minTempo   = 60.0 // beats a minute
	maxTempo   = 200.0
)

// apply makes the lights match the state; first = after a start or Back to remote, without fades.
func (l *Link) apply(first bool) {
	e, cfg, s := l.eng, l.eng.Cfg, l.state
	cfg.Scenes = s.scenes
	if s.Groups != nil {
		l.applyGroups(*s.Groups)
	}
	if s.Setup != nil {
		l.applySetup(s.Setup)
	}
	l.applyTest(s)
	l.consoleGone(s)
	e.HandedOver = s.HandedOver // in local mode too: two senders would fight
	if s.Venue != nil {
		if maps := engine.VenueMaps(s.Venue, cfg.Zones); !reflect.DeepEqual(maps, e.Venue) {
			e.Venue = maps
		}
	}
	l.applyMoment(s)
	l.applySongs(s.Songs)
	if s.Claim > cfg.LinkClaim { // someone pressed Take back control
		cfg.LinkClaim = s.Claim
		l.Mode = Remote
	}
	l.dirty = true
	if l.Mode != Remote {
		e.Flash = nil
		return
	}
	l.quick = quick{} // XI Booking's state is the truth again
	l.applyTempo(s)
	own := map[string]config.Look{}
	keep := map[string]bool{}
	for id, look := range s.Overrides {
		if look != nil {
			own[id], keep[id] = lookOf(look), true
		}
	}
	sync := s.beat()
	pilot := engine.Autopilot{Keep: keep, Beat: sync}
	if a := s.Autopilot; a != nil {
		pilot.Scenes, pilot.Loops, pilot.BPM = a.Scenes, a.Loops, a.BPM
		if a.BPM == 0 {
			pilot.BPM = 120
		}
	}
	if s.Playlist != nil {
		pilot = s.Playlist.pilot(keep, sync)
	}
	was := l.run()
	e.SetAutopilot(pilot)
	l.keepBlock()
	id := l.pilotOn()
	if id == "" {
		id = s.SceneID
	}
	sc := e.Scene(id)
	restart := sc != nil && (first || sc.ID != cfg.CurrentScene || l.run() != "" && l.run() != was)
	fade := changeFade
	if restart {
		fade = sc.Fade
		if s.SceneFade != nil && e.Autopilot == nil {
			fade = clamp(*s.SceneFade, 0, 10)
		}
	}
	if first {
		fade = 0
	}
	if restart && e.Autopilot != nil {
		e.ByItself(keep)
	}
	e.Show(sc, restart, own, fade)
	l.pressed(s, first)
	cfg.MasterLevel = 1
	if s.Master != nil {
		cfg.MasterLevel = clamp(*s.Master, 0, 1)
	}
	cfg.AreaLevels = map[string]float64{}
	for area, level := range s.AreaLevels {
		cfg.AreaLevels[area] = clamp(level, 0, 1)
	}
	e.Blackout = s.Blackout
	if sync != nil {
		e.Beat = *sync
		if e.Autopilot != nil && sc != nil && sc.Beat != nil {
			e.Beat = *sc.Beat
		}
	}
	if v := s.number(); !first && v > l.applied {
		// straight away: the phone's "Sending" becomes "On the lights"
		l.applied = v
		at, token := stamp(l.now()), l.token()
		l.do(func() func() {
			l.server.post(token, map[string]any{"applied": map[string]any{"version": v, "at": at}, "sentAt": stamp(l.now())})
			return func() {} // the next status report says the same
		})
	}
}

// pressed starts the lights that wait for a person, when XI Booking says someone just played or changed something on
// them. It only says so for a minute, so a press from before this PC was on doesn't count. first = a restart or
// Back to remote: not someone starting them.
func (l *Link) pressed(s *State, first bool) {
	if s.Groups == nil {
		return
	}
	for _, g := range *s.Groups {
		if g.Pressed == "" || l.press[g.ID] == g.Pressed {
			continue
		}
		if l.press == nil {
			l.press = map[string]string{}
		}
		l.press[g.ID] = g.Pressed
		if !first {
			l.eng.ByPerson(g.ID)
		}
	}
}

// applyTempo follows a tapped tempo. The same tap again keeps the beat where it is.
func (l *Link) applyTempo(s *State) {
	if s.Tempo == nil || s.Tempo.BPM <= 0 {
		l.tapID = ""
		l.eng.Tracker.Tap(0, 0)
	} else if s.Tempo.ID != l.tapID || l.tapID == "" {
		l.tapID = s.Tempo.ID
		l.eng.Tracker.Tap(clamp(s.Tempo.BPM, minTempo, maxTempo), s.beatAt)
	}
}

// lookOf is a look as XI Booking sent it, or one put there by a tap here.
func lookOf(v any) config.Look {
	if look, ok := v.(config.Look); ok {
		return look
	}
	return config.ParseLook(v)
}

// pilot is a playlist the way the engine runs it.
func (p *PlaylistIn) pilot(keep map[string]bool, sync *beat.Settings) engine.Autopilot {
	a := engine.Autopilot{Keep: keep, Beat: sync, Run: p.Run, From: p.From, Once: !p.Repeat, Stops: []engine.Stop{}}
	for _, b := range p.Items {
		a.Scenes = append(a.Scenes, b.Scene)
		a.Stops = append(a.Stops, engine.Stop{ID: b.ID, Seconds: b.Seconds, Beats: b.Beats})
	}
	return a
}

// run is the playlist's run, "" = none is on.
func (l *Link) run() string {
	if a := l.eng.Autopilot; a != nil && a.Stops != nil {
		return a.Run
	}
	return ""
}

// block is the playlist's block that's on.
func (l *Link) block() string {
	if a := l.eng.Autopilot; a != nil && a.Stops != nil {
		return a.Stops[a.Index].ID
	}
	return ""
}

// keepBlock has the saved state say which block is on, so a restart comes back to it.
func (l *Link) keepBlock() {
	if b := l.block(); b != "" && l.state != nil && l.state.Playlist != nil && l.state.Playlist.From != b {
		p := *l.state.Playlist // replaced whole: the last one may be on its way to the settings file
		p.From = b
		l.state.Playlist = &p
	}
}

func (l *Link) pilotOn() string {
	if a := l.eng.Autopilot; a != nil {
		return a.Scenes[a.Index]
	}
	return ""
}

// applyMoment is what runs out by itself: the board's Flash and the live channel view.
func (l *Link) applyMoment(s *State) {
	e := l.eng
	until := func(seconds float64) float64 { return e.Mono() + clamp(seconds, 0, maxHeld) }
	e.Flash, e.Watch = nil, nil
	if s.Flash != nil {
		e.Flash = &engine.Flash{Zones: s.Flash.Zones, Until: until(s.Flash.SecondsLeft), Strobe: min(max(s.Flash.Strobe, 0), 1)}
	}
	if s.Watch != nil {
		e.Watch = &engine.Watch{IP: s.Watch.IP, Port: s.Watch.Port, Until: until(s.Watch.SecondsLeft)}
	}
}

// applyTest is Lights -> Test, the aim pad and the lamps. They work in local mode too: they're for setting up, not the show.
func (l *Link) applyTest(s *State) {
	e := l.eng
	now := e.Clock()
	if t := s.Test; t == nil || t.Zone == "" {
		e.Test, l.testID = nil, ""
	} else if e.Test == nil || l.testID != t.ID {
		own := func(n *int) *int {
			if n == nil || *n < 0 {
				return nil
			}
			return n
		}
		e.Test = &engine.Test{Zone: t.Zone, Start: now, Until: now + t.SecondsLeft, Light: own(t.Light), Channel: own(t.Channel)}
		l.testID = t.ID
	}
	for _, c := range s.Lamps {
		if c.Zone == "" || c.ID == "" || l.lampID[c.Zone] == c.ID {
			continue
		}
		if l.lampID == nil {
			l.lampID, e.Lamps = map[string]string{}, map[string]engine.Lamp{}
		}
		l.lampID[c.Zone] = c.ID
		e.Lamps[c.Zone] = engine.Lamp{On: c.On, Start: e.Mono()}
	}
	e.Aim = nil
	if a := s.Aiming; a != nil && a.Zone != "" {
		e.Aim = &engine.Aim{Zone: a.Zone, Light: a.Light, Pan: clamp(a.Pan, 0, 1), Tilt: clamp(a.Tilt, 0, 1), Until: now + a.SecondsLeft, Solo: a.Solo, Mark: a.Mark}
	}
}

// applyGroups turns the lights added on XI Booking's Lights page into zones: added, changed and removed to match. Zones
// made by hand (the main array) are left alone, and a zone keeps its look when its lights change.
func (l *Link) applyGroups(groups []Group) {
	cfg := l.eng.Cfg
	want := map[string]config.Zone{}
	var order []string
	for _, g := range groups {
		if g.ID == "" {
			continue
		}
		if _, twice := want[g.ID]; !twice {
			order = append(order, g.ID)
		}
		want[g.ID] = groupZone(g)
	}
	var zones []config.Zone
	changed := false
	for _, z := range cfg.Zones {
		w, ok := want[z.ID]
		if !ok {
			if z.Source == "booking" {
				l.eng.Forget(z.ID)
				changed = true
				continue
			}
			zones = append(zones, z)
			continue
		}
		delete(want, z.ID)
		w.Look, w.Brightness, w.Region = z.Look, z.Brightness, z.Region
		changed = changed || !reflect.DeepEqual(z, w)
		zones = append(zones, w)
	}
	for _, id := range order {
		if w, ok := want[id]; ok {
			w.Look = config.ParseLook(map[string]any{"mode": "off"})
			zones = append(zones, w)
			changed = true
		}
	}
	if changed {
		cfg.Zones = zones
		l.dirty = true
	}
}

func groupZone(g Group) config.Zone {
	f := map[string]any{
		"id": g.ID, "source": "booking", "name": "Lights", "area": g.Area, "ip": g.IP,
		"net": g.Port >> 8 & 0x7F, "subnet": g.Port >> 4 & 0x0F, "universe": g.Port & 0x0F,
		"start_channel": g.Start, "flip_x": g.Reverse, "channels": g.Channels, "spots": g.Spots, "dead": g.Dead, "by_hand": g.ByHand,
	}
	if g.Name != "" {
		f["name"] = cut(g.Name, 60)
	}
	z, _ := config.ParseZone(f)
	f["cols"] = max(1, g.Count) * z.Sections() // a pixel bar of 8 sections is 8 pixels wide for every light
	f["map"] = g.Map
	z, _ = config.ParseZone(f)
	return z
}

// applySetup makes the changes from Boxes & zones. This PC keeps the zones and settings; every change has its own id
// and is made once, in order, in local mode too. XI Booking drops it when the status report lists the id as done.
func (l *Link) applySetup(s *Setup) {
	cfg := l.eng.Cfg
	l.extraIPs = nil
	for _, ip := range s.Boxes[:min(len(s.Boxes), boxes.Max)] {
		if config.UsableIP(ip) {
			l.extraIPs = append(l.extraIPs, ip)
		}
	}
	for _, e := range s.Edits {
		id := cut(e.ID, 60)
		if id == "" || slices.Contains(cfg.SetupDone, id) {
			continue
		}
		if err := l.edit(e); err != nil { // never tried again: it can't get better
			log.Printf("a change from XI Venue Management was skipped: %v", err)
		}
		cfg.SetupDone = append(cfg.SetupDone, id)
		cfg.SetupDone = cfg.SetupDone[max(0, len(cfg.SetupDone)-setupKept):]
		l.changed()
		l.nextStatus = 0 // someone is watching the phone for it
	}
}

func (l *Link) edit(e Edit) error {
	cfg := l.eng.Cfg
	find := func(id string) int {
		return slices.IndexFunc(cfg.Zones, func(z config.Zone) bool { return z.ID == id })
	}
	at := find(e.Zone)
	if at >= 0 && (cfg.Zones[at].Source == "booking" || len(cfg.Zones[at].Channels) > 0) && e.Kind != "order" {
		return nil // lights from the Lights page are changed there
	}
	switch e.Kind {
	case "zone":
		if at >= 0 {
			z, err := cfg.Zones[at].WithSetup(e.Fields)
			if err != nil {
				return err
			}
			cfg.Zones[at] = z
		} else if e.New && config.UsableZoneID(e.Zone) {
			z, err := config.ParseZone(map[string]any{"id": e.Zone})
			if err == nil {
				z, err = z.WithSetup(e.Fields)
			}
			if err != nil {
				return err
			}
			after := find(e.After)
			if after < 0 {
				after = len(cfg.Zones) - 1
			}
			cfg.Zones = slices.Insert(cfg.Zones, after+1, z)
		}
	case "remove":
		if at >= 0 {
			l.eng.Forget(e.Zone)
			cfg.Zones = slices.Delete(cfg.Zones, at, at+1)
		}
	case "order":
		place := func(z config.Zone) int { // zones it didn't know about stay at the end
			if i := slices.Index(e.Zones, z.ID); i >= 0 {
				return i
			}
			return len(e.Zones)
		}
		slices.SortStableFunc(cfg.Zones, func(a, b config.Zone) int { return place(a) - place(b) })
	case "settings":
		if err := cfg.ChangeSettings(e.Fields); err != nil {
			return err
		}
		if name, ok := e.Fields["play"].(string); ok {
			return l.eng.PlayNamed(name)
		}
	}
	return nil
}
