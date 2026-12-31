package link

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

const (
	maxReports     = 50
	maxReportTries = 20 // XI Booking answered with an error this often: give that report up
)

// ---- the time

// clockError is how far this PC's clock is ahead of XI Booking's (the venue PC's was 73 minutes slow once); 0 when it's
// not known.
func (l *Link) clockError() time.Duration {
	at, heard := l.server.clock()
	if at.IsZero() {
		return 0
	}
	now := l.now()
	return now.Round(0).Sub(at.Add(now.Sub(heard))) // counted on from its last answer by a clock that never jumps
}

// cueNow is the time cues go by: this PC's clock, or XI Booking's when they disagree.
func (l *Link) cueNow() time.Time {
	now := l.now().Round(0)
	if off := l.clockError(); off.Abs().Seconds() > clockOff {
		return now.Add(-off)
	}
	return now
}

// ---- cues

type cue struct {
	Cue
	at time.Time
}

// cues are tonight's, in order.
func (l *Link) cues() []cue {
	if l.state == nil {
		return nil
	}
	var out []cue
	for _, c := range l.state.Cues {
		if at, ok := parseTime(c.At); ok && c.ID != "" {
			out = append(out, cue{c, at})
		}
	}
	slices.SortStableFunc(out, func(a, b cue) int { return a.at.Compare(b.at) })
	return out
}

// held is a cue switched off for tonight.
func (l *Link) held(at time.Time) bool {
	if l.state.HoldUntil == nil {
		return false
	}
	until, ok := parseTime(*l.state.HoldUntil)
	return ok && at.Before(until)
}

// fireCues plays every cue whose time came since the last look. t is cueNow.
func (l *Link) fireCues(t time.Time) {
	since, m, before := l.cueCheck, l.eng.Mono(), l.cueMono
	l.cueCheck, l.cueMono = t, m
	passed := time.Duration((m - before) * float64(time.Second))
	if t.Sub(since) > passed+clockOff*time.Second {
		since = t.Add(-passed) // the clock was put right: what it jumped over didn't come due just now
	}
	if l.Status != Paired || l.Mode != Remote || l.state == nil || len(l.state.Cues) == 0 {
		return
	}
	for _, c := range l.cues() {
		if !c.at.After(since) || c.at.After(t) || l.fired[c.ID] || l.held(c.at) {
			continue
		}
		l.fired[c.ID] = true
		if !l.playable(c.Playlist) && l.eng.Scene(c.SceneID) == nil { // whatever is on goes on
			l.eng.Report("The scheduled scene %q isn't there any more, so it was skipped.", cut(c.Label, 80))
			continue
		}
		log.Printf("scheduled scene %q starts, due %s", cut(c.Label, 80), c.at.Local().Format("3:04:05 PM"))
		l.stopPilot()
		played := Tap{Kind: "scene", SceneID: c.SceneID}
		if l.playList(c.Playlist) {
			played.Cue = c.ID
		} else if !l.playScene(c.SceneID, nil) {
			continue
		}
		l.eng.ByItself(nil) // nobody pressed anything: lights that wait for a person stay dark
		l.report(&report{cue: c.ID, change: l.change(played)})
	}
}

// playScene plays a scene picked here (a cue, the local page). The saved state says so too, for a restart or Back to
// remote before XI Booking has recorded it.
func (l *Link) playScene(id string, fade *float64) bool {
	if !l.eng.ApplyScene(id, fade, nil, nil) {
		return false
	}
	l.eng.Blackout = false
	l.quick = quick{}
	if s := l.state; s != nil {
		s.SceneID, s.Overrides, s.Blackout, s.SceneFade = id, nil, false, nil
		if b := l.eng.Scene(id).Beat; b != nil {
			s.Beat = map[string]any{"on": b.On, "low": float64(b.Low), "high": float64(b.High), "bar": b.Bar, "areas": texts(b.Areas)}
		}
	}
	l.changed()
	return true
}

// playable: at least one block has a scene that's here.
func (l *Link) playable(p *PlaylistIn) bool {
	return p != nil && slices.ContainsFunc(p.Items, func(b BlockIn) bool {
		return l.eng.Scene(b.Scene) != nil && (b.Seconds > 0 || b.Beats > 0)
	})
}

// playList starts a scheduled playlist at its first block. false = there's none, or nothing on it can be played.
func (l *Link) playList(p *PlaylistIn) bool {
	if p == nil {
		return false
	}
	l.eng.SetAutopilot(p.pilot(map[string]bool{}, l.state.beat()))
	first := l.pilotOn()
	if first == "" {
		return false
	}
	l.eng.ApplyScene(first, nil, nil, l.eng.Autopilot.Beat)
	l.eng.Blackout = false
	l.quick = quick{}
	s := l.state
	s.Playlist, s.SceneID, s.Overrides, s.Blackout, s.SceneFade = p, first, nil, false, nil
	l.changed()
	return true
}

func texts(in []string) []any {
	out := []any{}
	for _, s := range in {
		out = append(out, s)
	}
	return out
}

// stopPilot: a cue or a scene picked by hand wins over Autopilot; XI Booking turns it off too when it records that.
func (l *Link) stopPilot() {
	l.eng.SetAutopilot(engine.Autopilot{})
	if l.state != nil {
		l.state.Autopilot, l.state.Playlist = nil, nil
	}
}

// ---- what happened here, for XI Booking to record before its state counts again

type report struct {
	cue    string // "it fired just now"; "" = send the change
	change change
	next   float64
	tries  int
}

type change struct {
	At   string `json:"at"`
	ID   string `json:"id"`
	What Tap    `json:"what"`
}

func (l *Link) change(what Tap) change {
	l.seq++
	return change{stamp(l.now()), fmt.Sprintf("%d-%d", l.now().Unix(), l.seq), what}
}

func (l *Link) report(r *report) {
	l.reports = append(l.reports, r)
	if len(l.reports) > maxReports {
		log.Printf("%d changes made here are waiting for XI Venue Management: the oldest isn't told", maxReports)
	}
	l.reports = l.reports[max(0, len(l.reports)-maxReports):]
	l.reportN++
}

func (l *Link) sendReport(t float64) {
	if l.reporting || len(l.reports) == 0 || t < l.reports[0].next {
		return
	}
	r := l.reports[0]
	r.next = t + retryAfter
	body := map[string]any{"localChange": r.change}
	if r.cue != "" {
		body = map[string]any{"cueFired": r.cue}
	}
	l.reporting = true
	token := l.token()
	l.do(func() func() {
		body["sentAt"] = stamp(l.now()) // this PC's clock when it went, so XI Booking can line up the clocks
		err := l.server.post(token, body)
		return func() {
			l.reporting = false
			if len(l.reports) > 0 && l.reports[0] == r {
				l.reported(err)
			}
		}
	})
}

// reported is XI Booking's answer to the oldest report.
func (l *Link) reported(err error) {
	r := l.reports[0]
	if errors.Is(err, errUnknownKey) {
		l.trouble(err)
		return
	}
	if err != nil {
		// Too late for "it fired just now". Sent again as a change made here at that moment, so XI Booking keeps it in
		// order with anything changed since.
		r.cue = ""
		var no refused
		answered := errors.As(err, &no)
		if answered {
			r.tries++
		}
		if !(answered && no.code >= 400 && no.code < 500) && r.tries < maxReportTries {
			return // no internet, or XI Booking is having trouble: tried again
		}
		log.Printf("XI Venue Management didn't take a change made here (%s at %s): %v", r.change.What.Kind, r.change.At, err)
	}
	// recorded (or XI Booking knew of something newer, or can't take it): on to the next
	l.reports = l.reports[1:]
	if len(l.reports) == 0 {
		l.nextSync = 0 // its state is the truth again
	}
}

// ---- the local backup page

// Tap is something pressed on the local page, in the words XI Booking records (its src/lib/lighting-quick.ts
// readLocalWhat).
type Tap struct {
	Kind    string // scene, colour, back, master, blackout or takeBack
	SceneID string
	Cue     string // the cue that started a playlist, for XI Booking to look it up by
	Snap    bool
	Name    string
	Target  string
	Level   int // percent
	On      bool
}

// MarshalJSON leaves out what the kind doesn't have.
func (t Tap) MarshalJSON() ([]byte, error) {
	m := map[string]any{"kind": t.Kind}
	switch t.Kind {
	case "scene":
		m["sceneId"], m["snap"] = t.SceneID, t.Snap
		if t.Cue != "" {
			m["cue"] = t.Cue
		}
	case "colour":
		m["name"], m["target"] = t.Name, t.Target
	case "master":
		m["level"] = t.Level
	case "blackout":
		m["on"] = t.On
	}
	return json.Marshal(m)
}

// quick is a quick colour from the local page: what the zones had before.
type quick struct {
	name   string
	before map[string]config.Look
}

var quickColours = []QuickColour{{"Red", "#ff0000"}, {"Amber", "#ff9a00"}, {"Warm white", "#ffd9a0"},
	{"Blue", "#0010ff"}, {"Purple", "#7a00ff"}, {"Pink", "#ff1a8c"}, {"Green", "#00ff20"}}

func (l *Link) colours() []QuickColour {
	if l.state != nil && len(l.state.Quick) > 0 {
		return l.state.Quick
	}
	return quickColours
}

// colourable: quick colours skip hazers and switches (a plain colour would switch the haze off).
func colourable(z *config.Zone) bool {
	return z.Enabled && !slices.ContainsFunc(z.Channels, func(c config.Channel) bool {
		return c.Job == "haze" || c.Job == "fan" || c.Job == "relay"
	})
}

func areaName(z *config.Zone) string {
	if z.Area == "" {
		return "Other"
	}
	return z.Area
}

// Tap puts what was pressed on the lights now, the same as a change from XI Booking, which then records it when it can
// (the last change wins there). false = nothing to do.
func (l *Link) Tap(t Tap) bool {
	e, cfg := l.eng, l.eng.Cfg
	changed := map[string]config.Look{}
	switch t.Kind {
	case "scene":
		if e.Scene(t.SceneID) == nil {
			return false
		}
		l.stopPilot()
		var fade *float64
		if t.Snap {
			fade = new(changeFade)
		}
		l.playScene(t.SceneID, fade)
		e.ByPerson()
	case "colour":
		i := slices.IndexFunc(l.colours(), func(c QuickColour) bool { return c.Name == t.Name })
		if i < 0 {
			return false
		}
		look := config.ParseLook(map[string]any{"mode": "solid", "color": l.colours()[i].Color})
		before := l.quick.before
		if before == nil {
			before = map[string]config.Look{}
		}
		for i := range cfg.Zones {
			z := &cfg.Zones[i]
			if !colourable(z) || t.Target != "*" && t.Target != "" && t.Target != areaName(z) {
				continue
			}
			if _, ok := before[z.ID]; !ok {
				before[z.ID] = z.Look
			}
			e.SetLook(z, look, changeFade, nil)
			changed[z.ID] = look
			e.ByPerson(z.ID)
			if e.Autopilot != nil {
				e.Autopilot.Keep[z.ID] = true
			}
		}
		l.quick = quick{t.Name, before}
		e.Blackout = false
	case "back":
		sc := e.Scene(cfg.CurrentScene)
		for i := range cfg.Zones {
			z := &cfg.Zones[i]
			if look, ok := l.quick.before[z.ID]; ok {
				e.SetLook(z, look, changeFade, nil)
				changed[z.ID] = z.Look
			} else if sc != nil && len(l.quick.before) == 0 && e.Rejoin(z, sc, changeFade) {
				changed[z.ID] = z.Look
			}
		}
		l.quick = quick{}
		e.Blackout = false
	case "master":
		cfg.MasterLevel = clamp(float64(t.Level)/100, 0, 1)
	case "blackout":
		e.Blackout = t.On
	case "takeBack": // from the console, also when the internet is down
		e.HandedOver = false
		l.boxes.TakeBack()
		l.stepAside()
		if l.state != nil {
			l.state.HandedOver = false
		}
	default:
		return false
	}
	if s := l.state; s != nil { // for a restart before XI Booking has recorded this
		own := maps.Clone(s.Overrides)
		if own == nil {
			own = map[string]any{}
		}
		for id, look := range changed {
			own[id] = look
		}
		s.Overrides, s.Master, s.Blackout = own, new(cfg.MasterLevel), e.Blackout
	}
	if l.Status == Paired {
		l.report(&report{change: l.change(t)})
	}
	l.changed()
	return true
}

// Page is what the local page shows.
type Page struct {
	Scenes     []PageScene   `json:"scenes"`
	Current    string        `json:"current"`
	Quick      string        `json:"quick"`
	Colours    []QuickColour `json:"colours"`
	Targets    []string      `json:"targets"`
	Target     string        `json:"target"`
	Master     int           `json:"master"`
	Blackout   bool          `json:"blackout"`
	HandedOver bool          `json:"handedOver"`
	Console    string        `json:"console"` // who has the stage by itself, in words
}

// Page is worked out anew each time.
func (l *Link) Page() *Page {
	cfg, e := l.eng.Cfg, l.eng
	p := &Page{Scenes: []PageScene{}, Current: cfg.CurrentScene, Quick: l.quick.name, Colours: []QuickColour{}, Targets: []string{},
		Target: "*", Master: int(math.Round(cfg.MasterLevel * 100)), Blackout: e.Blackout, HandedOver: e.HandedOver, Console: l.Console()}
	for _, c := range l.colours() {
		p.Colours = append(p.Colours, QuickColour{c.Name, config.ParseLook(map[string]any{"color": c.Color}).Color})
	}
	var pins []string
	want := ""
	if l.state != nil {
		pins, want = l.state.GridPins, l.state.QuickOn
	}
	place := func(id string) int { // pinned scenes first
		if i := slices.Index(pins, id); i >= 0 {
			return i
		}
		return len(pins)
	}
	for i := range cfg.Scenes {
		sc := &cfg.Scenes[i]
		b := PageScene{ID: sc.ID, Name: sc.Name, Swatch: "", Strobe: sc.Beat.Flashes()}
		for i := range cfg.Zones {
			look, ok := sc.Looks[cfg.Zones[i].ID]
			if !ok {
				continue
			}
			b.Strobe = b.Strobe || look.Flashes()
			if b.Swatch == "" && (look.Mode == "solid" || look.Mode == "pattern") && look.Level > 0 {
				b.Swatch = look.Color
			}
		}
		if b.Swatch == "" {
			b.Swatch = "#d6d3d1"
		}
		p.Scenes = append(p.Scenes, b)
	}
	slices.SortStableFunc(p.Scenes, func(a, b PageScene) int { return place(a.ID) - place(b.ID) })
	for i := range cfg.Zones {
		if z := &cfg.Zones[i]; colourable(z) && !slices.Contains(p.Targets, areaName(z)) {
			p.Targets = append(p.Targets, areaName(z))
		}
	}
	p.Targets = append(p.Targets, "*")
	if slices.Contains(p.Targets, want) {
		p.Target = want
	} else if i := slices.IndexFunc(p.Targets, func(t string) bool { return strings.EqualFold(t, "stage") }); i >= 0 {
		p.Target = p.Targets[i]
	}
	return p
}

// PageScene is a button. Strobe asks first.
type PageScene struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Swatch string `json:"swatch"`
	Strobe bool   `json:"strobe"`
}
