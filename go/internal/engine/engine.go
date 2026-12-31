// Package engine turns the settings into light: every frame it draws each zone's look and sends it to the boxes. It is
// xi_core.py's Engine in Go, checked against it value by value (parity_test.go).
//
// Everything here runs on one goroutine: the caller's. Inside a frame the zones are drawn on every processor core.
package engine

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/img"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/patterns"
)

const (
	releaseFrames  = 3   // dark frames sent to a universe no zone uses any more (the network can drop one)
	loopBeats      = 8   // a timeline's loop is two bars...
	loopSeconds    = 4.0 // ... or this long at 120 BPM, which is how the beat clock counts
	scrollCols     = 8   // words and drawings scroll this many bulbs a second per 1 of speed
	testStep       = 0.6 // seconds a light stays on in a test
	watchRate      = 10  // frames a second kept for the live channel view
	maxWatchFrames = 20
	parked         = "Parked"
	pointGlide     = 0.15 // seconds a head takes most of the way to where a finger points it
)

// sweepLeg is the seconds a moving head takes from one spot to the next.
var sweepLeg = map[int]float64{1: 20, 2: 40}

// Engine holds everything that's playing.
type Engine struct {
	Cfg     *config.Config
	Dir     string // the media folder is inside it, unless the settings give a full path
	Net     Sender
	Tracker *beat.Tracker
	Beat    beat.Settings
	Clock   func() float64 // wall clock in seconds, for tests and the aim pad sent by XI Booking
	Mono    func() float64 // seconds that only go forward

	Paused, Blackout bool
	HandedOver       bool                   // a console runs the lights: send nothing at all
	Away             map[string]bool        // boxes a console has by itself: send nothing to these
	Venue            map[string]*config.Map // zone id -> its lights on the grid the whole venue shares
	Autopilot        *Autopilot
	Song             *Song // a song's light show, over the scene. nil = none
	Flash            *Flash
	Test             *Test
	Aim              *Aim
	Lamps            map[string]Lamp // zone id -> the last lamp command
	Watch            *Watch
	WatchFrames      [][]byte
	Sent             int  // universes sent last frame
	AsPython         bool // tests: round as the Python app does, hold dimmers at full, always draw the main picture

	lit, used   map[string]bool // ByHand zones a person has started, and ones used at all since the program started
	main        mainPicture
	zones       map[string]*zoneState
	universes   map[place]*universe
	colourClock float64 // what colour changes count by, the same for every zone
	beatClock   float64 // the same bent to the beat: half a second is one beat
	patternDt   float64
	motionClock float64 // rounds of the heads' motions at speed 1, the same for every zone
	pace        float64 // how fast patterns run: 1, or a tapped tempo's share of 120 BPM
	beatPos     *float64
	ticks       int
	pilotPos    *float64
	sceneStart  float64
	songs       songState
	watchNext   float64
	wide        []*wideSource
	badMedia    sync.Map // path -> when to try it again
	problem     atomic.Pointer[problem]
	look        table
	curve       *curve
	curveGamma  float64
}

type table struct {
	key [2]float64
	v   [256]uint8
}

// Autopilot goes through scenes without anyone touching anything.
type Autopilot struct {
	Scenes []string
	Index  int
	Beats  float64
	Loops  int
	BPM    float64
	Keep   map[string]bool // zones someone set by hand, left alone
	Beat   *beat.Settings  // for scenes without their own

	// A playlist: every one of Scenes has its own length. Stops[i] goes with Scenes[i]; nil = Loops for all of them.
	Stops   []Stop
	Run     string  // a new one starts at From; the same one carries on in the block it's in
	From    string  // the block to start at, "" = the first
	Once    bool    // stay on the last block instead of starting over
	Seconds float64 // how long this block has been on
}

// Stop is one block of a playlist: it stays for some seconds, or for some beats of its scene's timeline.
type Stop struct {
	ID             string
	Seconds, Beats float64
}

// Flash is lights held at full white: zone id -> its lights, nil = all of them. Strobe above 0 also strobes those that can.
type Flash struct {
	Zones  map[string][]int
	Until  float64
	Strobe float64
}

// Test lights a zone's lights one after another; Light one light, blinking; Channel only that channel of it.
type Test struct {
	Zone           string
	Start, Until   float64
	Light, Channel *int
}

// Aim is the aim pad: a light of a zone (less than 0 = all) pointed by hand.
type Aim struct {
	Zone      string
	Light     int
	Pan, Tilt float64
	Until     float64
	Solo      bool // the zone's other lights are dark meanwhile
	Mark      bool // marking a dead zone: lit inside one too
}

// Watch is the universe someone is looking at on XI Booking.
type Watch struct {
	IP    string
	Port  int
	Until float64
}

type zoneState struct {
	sources   map[string]*source // by slot: "cur", "old", and "cur/0", "cur/1"... for single lights
	drawings  map[string]*keptDrawing
	fade      *fade
	started   float64 // beatClock when its look began, for timelines
	relay     bool
	heads     []headAt // where its moving heads may be, for the dead zones
	headsTick int      // the frame that was worked out in
	sweep     float64
	pointed   [][2]float64 // where its heads point, for the way to a new place
	facing    [][2]float64 // the same with their motion, as last sent
	swings    []swing      // their motion; nil until a look has one
	songFrom  *light       // what it showed when a song's show began or ended, while that fades
	grid      *light
	enc       []uint8
	resize    img.Resizer
}

type keptDrawing struct {
	key drawingKey
	d   *drawing
}

type fade struct {
	from      config.Look
	start     float64
	t, dur    float64
	levelOnly bool // the same video or picture keeps playing; only its brightness fades
}

// source is what a look plays from: a pattern, a drawing's scroll, a picture or a video.
type source struct {
	key    string
	t      float64
	draw   patterns.Drawer
	scroll float64
	still  *img.Image
	media  media
}

func (s *source) close() {
	if s != nil && s.media != nil {
		s.media.close()
	}
}

// clone is the same moment again, for a look that carries on while the old one fades.
func (s *source) clone() *source {
	c := *s
	if s.draw != nil {
		c.draw = s.draw.Clone()
	}
	return &c
}

type wideSource struct {
	key  shareKey
	src  *source
	used bool
}

// universe is what a box last got.
type universe struct {
	place
	data    [512]byte
	written bool // this frame
	used    int  // channels written this frame
	live    int  // channels this app has been sending
	dark    int  // dark frames still to send, once nobody uses it
	was     int  // channels to darken
}

// New sets everything up; nothing is sent until the first Tick.
func New(cfg *config.Config, dir string, net Sender) *Engine {
	start := time.Now()
	e := &Engine{Cfg: cfg, Dir: dir, Net: net, Tracker: beat.NewTracker(), Beat: beat.Default(),
		Clock:     func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		Mono:      func() float64 { return time.Since(start).Seconds() },
		zones:     map[string]*zoneState{},
		universes: map[place]*universe{},
	}
	if e.Play(cfg.LastPlayed) != nil {
		e.Play(patternPrefix + patterns.All[0].Name)
	}
	return e
}

// Playing is what the main picture shows, as XI Booking names it: "pattern:Noise" or a file's name.
func (e *Engine) Playing() string { return playName(e.main.entry) }

func playName(entry string) string {
	if strings.HasPrefix(entry, patternPrefix) {
		return entry
	}
	return filepath.Base(entry)
}

// PlayNamed puts what XI Booking calls that name on the main picture.
func (e *Engine) PlayNamed(name string) error {
	for _, entry := range e.Playlist() {
		if playName(entry) == name {
			return e.Play(entry)
		}
	}
	return fmt.Errorf("%s isn't here", name)
}

// problem is something that went wrong. While it goes on it's reported again every few seconds at least.
type problem struct {
	text string
	at   float64
}

const problemFor = 60.0 // long enough for XI Booking to hear about it, not so long that a fixed one lives on

// Problem is what went wrong while drawing in the last minute, "" when nothing has.
func (e *Engine) Problem() string {
	if p := e.problem.Load(); p != nil && e.Mono()-p.at < problemFor {
		return p.text
	}
	return ""
}

// Report is something XI Booking and the log should hear about.
func (e *Engine) Report(format string, a ...any) {
	e.problem.Store(&problem{fmt.Sprintf(format, a...), e.Mono()})
}

func (e *Engine) state(id string) *zoneState {
	st := e.zones[id]
	if st == nil {
		st = &zoneState{sources: map[string]*source{}, drawings: map[string]*keptDrawing{}}
		e.zones[id] = st
	}
	return st
}

// MediaDir is the folder with the pictures and videos.
func (e *Engine) MediaDir() string {
	if filepath.IsAbs(e.Cfg.MediaFolder) {
		return e.Cfg.MediaFolder
	}
	return filepath.Join(e.Dir, e.Cfg.MediaFolder)
}

// ZoneGrid is the zone's colours as last drawn, nil before that.
func (e *Engine) ZoneGrid(id string) *img.Image {
	if g := e.state(id).grid; g != nil {
		return g.image()
	}
	return nil
}

// Tick draws one frame, dt seconds after the last, and sends it.
func (e *Engine) Tick(dt float64) {
	cfg := e.Cfg
	step := dt
	e.ticks++
	if e.Paused {
		step = 0
	} else {
		e.patternDt = e.motion(dt)
		e.colourClock += dt * e.pace
		e.motionClock += dt * e.tempo() / motionCycle
		e.beatClock += e.patternDt
		e.runAutopilot(dt)
	}
	e.wake()
	e.stepSong(dt)
	e.drawMain(step)
	if e.curve == nil || e.curveGamma != cfg.Gamma {
		e.curve, e.curveGamma = newCurve(cfg.Gamma), cfg.Gamma
	}
	for _, w := range e.wide {
		w.used = false
	}
	e.drawZones(step, dt)
	e.wide = slices.DeleteFunc(e.wide, func(w *wideSource) bool { return !w.used })
	e.send()
}

// drawZones draws every zone. Zones that share a picture are drawn one after another, the rest at the same time.
func (e *Engine) drawZones(dt, real float64) {
	shares := map[string]bool{} // areas with a venue-wide look somewhere
	for i := range e.Cfg.Zones {
		if z := &e.Cfg.Zones[i]; z.Enabled && z.Map != nil && e.anyLook(z, isWide) {
			shares[z.Area] = true
		}
	}
	var jobs [][]*config.Zone
	at := map[string]int{}
	for i := range e.Cfg.Zones {
		z := &e.Cfg.Zones[i]
		e.state(z.ID)
		if !z.Enabled {
			continue
		}
		key := "zone " + z.ID
		switch {
		case z.Map != nil && shares[z.Area] || z.Map == nil && e.anyLook(z, isWide):
			key = "venue"
		case z.Map != nil:
			key = "area " + z.Area
		}
		if n, ok := at[key]; ok {
			jobs[n] = append(jobs[n], z)
			continue
		}
		at[key] = len(jobs)
		jobs = append(jobs, []*config.Zone{z})
	}
	run := func(job []*config.Zone) {
		f := &frame{Engine: e, dt: dt, real: real, pictures: map[shareKey]*picture{}}
		for _, z := range job {
			f.zone(z)
		}
	}
	workers := min(len(jobs), runtime.GOMAXPROCS(0))
	if workers <= 1 {
		for _, j := range jobs {
			run(j)
		}
		return
	}
	var next atomic.Int64
	var wait sync.WaitGroup
	for range workers {
		wait.Go(func() {
			for n := int(next.Add(1)) - 1; n < len(jobs); n = int(next.Add(1)) - 1 {
				run(jobs[n])
			}
		})
	}
	wait.Wait()
}

// anyLook says whether anything a zone may be drawing right now matches.
func (e *Engine) anyLook(z *config.Zone, match func(*config.Look) bool) bool {
	if fd := e.state(z.ID).fade; fd != nil && inLook(&fd.from, match) {
		return true
	}
	return inLook(&z.Look, match)
}

func inLook(l *config.Look, match func(*config.Look) bool) bool {
	if match(l) {
		return true
	}
	for i := range l.Picks {
		if match(&l.Picks[i].Look) {
			return true
		}
	}
	for i := range l.Steps {
		if inLook(&l.Steps[i].Look, match) {
			return true
		}
	}
	return false
}

func isWide(l *config.Look) bool    { return l.Wide }
func isFollow(l *config.Look) bool  { return l.Mode == "follow" }
func hasParts(l *config.Look) bool  { return l.Steps != nil || l.Picks != nil || l.LightLevels != nil }
func atLeast0(n *int, max int) bool { return n != nil && *n >= 0 && *n < max }

// send merges the zones into universes and puts them on the network.
func (e *Engine) send() {
	e.Sent = 0
	if e.HandedOver {
		// A console runs the lights. One frame from here would be mixed in with its own, so nothing goes out: no look,
		// no dark frame, no blackout. The boxes hold what they had until the console starts.
		for k, u := range e.universes {
			if u.live == 0 {
				delete(e.universes, k)
			}
		}
		return
	}
	if e.Blackout {
		e.sendDark()
		return
	}
	var order []*universe
	for i := range e.Cfg.Zones {
		z := &e.Cfg.Zones[i]
		if !z.Enabled || z.Problem() != "" || e.Away[z.IP] || e.silent(z) {
			continue
		}
		st := e.state(z.ID)
		rows, cols := z.Rows, z.Cols
		if len(z.Channels) > 0 {
			rows, cols = 1, z.Lights()
		}
		if len(st.enc) != rows*cols*len(z.Layout) {
			continue // changed size and couldn't be drawn since
		}
		var u *universe
		patch(z, st.enc, rows, cols, func(port, start int, data []uint8) {
			if u == nil || u.port != port {
				if u = e.universe(place{z.IP, port}); !u.written {
					u.data, u.written, u.used = [512]byte{}, true, 0
					order = append(order, u)
				}
			}
			u.used = max(u.used, start+copy(u.data[start:], data))
		})
	}
	for k, u := range e.universes {
		if e.Away[u.ip] { // as when handed over
			if u.live == 0 {
				delete(e.universes, k)
			}
			continue
		}
		if u.written {
			// one that got shorter keeps its old length, so the channels nobody uses now go dark
			u.written, u.dark = false, 0
			u.live = max(u.used, u.live)
			continue
		}
		// A box holds the last frame it was sent. When the last zone on a universe is removed, switched off or moved,
		// send it dark a few times, or its lights would stay lit as they were.
		if u.live > 0 {
			u.was, u.live, u.dark = u.live, 0, releaseFrames
		}
		if u.dark == 0 {
			delete(e.universes, k)
			continue
		}
		e.Net.Send(u.ip, u.port, make([]byte, u.was))
		u.dark--
	}
	for _, u := range order {
		e.Net.Send(u.ip, u.port, u.data[:u.live])
	}
	e.Net.End()
	e.Sent = len(order)
	e.keepWatch(func(p place) []byte {
		if u := e.universes[p]; u != nil && slices.Contains(order, u) {
			return u.data[:u.live]
		}
		return nil
	})
}

// sendDark is a true blackout: all 512 channels at 0 on every universe any zone uses, on or off. Only a lamp command goes through.
func (e *Engine) sendDark() {
	sent := map[place][]byte{}
	dark := make([]byte, 512)
	var order []place
	for i := range e.Cfg.Zones {
		z := &e.Cfg.Zones[i]
		if z.Problem() != "" || e.Away[z.IP] || e.silent(z) {
			continue
		}
		for _, port := range Universes(z) {
			if p := (place{z.IP, port}); sent[p] == nil {
				sent[p] = dark
				order = append(order, p)
			}
		}
		if enc := make([]uint8, len(z.Channels)*z.Lights()); z.Enabled && e.lamps(z, enc) { // a lamp can be turned off in the dark
			patch(z, enc, 1, z.Lights(), func(port, start int, data []uint8) {
				p := place{z.IP, port}
				if u := sent[p]; &u[0] == &dark[0] {
					sent[p] = make([]byte, 512)
				}
				copy(sent[p][start:], data)
			})
		}
	}
	for _, p := range order {
		e.Net.Send(p.ip, p.port, sent[p])
	}
	e.Net.End()
	e.Sent = len(sent)
	e.keepWatch(func(p place) []byte { return sent[p] })
}

func (e *Engine) universe(p place) *universe {
	u := e.universes[p]
	if u == nil {
		u = &universe{place: p}
		e.universes[p] = u
	}
	return u
}

// keepWatch keeps a copy of what just went out on the universe someone is looking at.
func (e *Engine) keepWatch(sent func(place) []byte) {
	w, now := e.Watch, e.Mono()
	if w == nil || now >= w.Until {
		e.WatchFrames = nil
		return
	}
	if now < e.watchNext {
		return
	}
	e.watchNext = max(e.watchNext+1.0/watchRate, now)
	e.WatchFrames = append(e.WatchFrames, slices.Clone(sent(place{w.IP, w.Port})))
	e.WatchFrames = e.WatchFrames[max(0, len(e.WatchFrames)-maxWatchFrames):]
}

// AllDark sends a blackout a few times, so one lost packet can't leave lights on.
func (e *Engine) AllDark() {
	if e.HandedOver {
		return
	}
	for range 3 {
		e.sendDark()
		time.Sleep(20 * time.Millisecond)
	}
}

// Close stops anything still playing.
func (e *Engine) Close() {
	for id := range e.zones {
		e.Forget(id)
	}
	e.main.close()
}

// ---- time and the beat

// motion is how far patterns move this frame. Normally dt. While the CDJs play and Beat sync is on it follows the beat
// instead: the tempo sets the speed (normal at 120 BPM) and each beat gives the motion a push. A tapped tempo sets the
// speed of everything that isn't following a CDJ, without the push.
func (e *Engine) motion(dt float64) float64 {
	e.Tracker.SetNudge(float64(e.Cfg.BeatNudgeMS) / 1000)
	e.pace = 1
	if bpm, _, ok := e.Tracker.Tapped(); ok {
		e.pace = bpm / beat.MotionBPM
	}
	var pos *float64
	if e.Beat.On && e.Cfg.BeatMotion {
		if b, ok := e.Tracker.Beats(); ok {
			pos = &b
		}
	}
	before := e.beatPos
	e.beatPos = pos
	if d, ok := moved(before, pos); ok {
		return d * 60 / beat.MotionBPM
	}
	return dt * e.pace
}

// moved is the beats between two moments; not ok when one is missing or it's a jump (another deck, a long gap).
func moved(from, to *float64) (float64, bool) {
	if from == nil || to == nil {
		return 0, false
	}
	d := *to - *from
	return d, d >= 0 && d <= 2
}

// timelineStart is now, for a timeline that begins now: on the nearest beat when the DJ's or a tapped one is followed.
func (e *Engine) timelineStart() float64 {
	_, p, ok := e.Tracker.Tapped()
	if e.beatPos != nil {
		p = *e.beatPos
	} else if !ok {
		return e.beatClock
	}
	return e.beatClock - (p-math.Floor(p+0.5))*60/beat.MotionBPM
}

// StepIndex is which step of a timeline is on, `at` loops after it began. loops = how long each step stays, cycle = the
// whole scene's length: shorter steps play again until it ends, then everything starts over. The same as XI Booking's
// src/lib/lighting-timeline.ts blockAt.
func StepIndex(steps []config.Step, at float64, cycle int) int {
	sum := 0
	for _, s := range steps {
		sum += s.Loops
	}
	left := math.Mod(math.Mod(max(0, at), float64(max(1, cycle))), float64(max(1, sum)))
	for i, s := range steps {
		if left < float64(s.Loops) {
			return i
		}
		left -= float64(s.Loops)
	}
	return 0
}

// stepNow is the look a timeline that began at start is on; any other look is itself.
func (e *Engine) stepNow(l *config.Look, start float64) *config.Look {
	if len(l.Steps) == 0 {
		return l
	}
	return &l.Steps[StepIndex(l.Steps, (e.beatClock-start)/loopSeconds, l.Cycle)].Look
}

// ---- looks and scenes

// sameContent is two looks that show the same thing with other settings (brightness, colour, speed).
func sameContent(a, b *config.Look) bool {
	if a.Mode != b.Mode {
		return false
	}
	switch a.Mode {
	case "pattern":
		return a.Pattern == b.Pattern
	case "draw":
		return a.Pixels == b.Pixels
	case "media":
		return a.Media == b.Media
	}
	return false
}

// SetLook changes a zone's look, fading from the old one. start is when its timeline began, for a zone joining a scene
// that's already on; nil = now.
func (e *Engine) SetLook(z *config.Zone, look config.Look, seconds float64, start *float64) {
	st, old := e.state(z.ID), z.Look
	if sameLook(&old, &look) {
		if start != nil {
			st.started = *start
		}
		return
	}
	began := st.started
	switch {
	case start != nil:
		st.started = *start
	case !(old.Steps != nil && sameLoops(old.Steps, look.Steps)): // a nudged slider doesn't restart a timeline
		st.started = e.timelineStart()
	}
	was, now := e.stepNow(&old, began), e.stepNow(&look, st.started)
	st.drop("old") // from a fade that hadn't finished
	st.fade = nil
	z.Look = look
	if seconds <= 0 {
		return
	}
	fd := &fade{from: old, start: began, dur: seconds}
	st.fade = fd
	if st.sources["cur"] == nil {
		return
	}
	if !hasParts(&old) && !hasParts(&look) && old.Mode == "media" && sameContent(&old, &look) {
		fd.levelOnly = true // it can't play twice at once
		return
	}
	// the old look plays on while it fades out. The same pattern or words in other settings carry on from where they
	// are, instead of starting again at every nudge of a slider.
	type part struct {
		look *config.Look
		src  *source
	}
	var had []part
	take := func(slot string, l *config.Look) {
		if src := st.sources["cur"+slot]; src != nil {
			delete(st.sources, "cur"+slot)
			st.sources["old"+slot] = src
			had = append(had, part{l, src})
		}
	}
	carry := func(slot string, l *config.Look) {
		for _, p := range had {
			if l.Mode != "media" && sameContent(p.look, l) {
				st.sources["cur"+slot] = p.src.clone()
				return
			}
		}
	}
	eachPart(was, take)
	st.drop("cur") // single lights a timeline has moved on from
	eachPart(now, carry)
}

// eachPart is a look and then the looks of its single lights, with the end of the slot each plays in.
func eachPart(l *config.Look, f func(slot string, l *config.Look)) {
	f("", l)
	for i := range l.Picks {
		f(fmt.Sprintf("/%d", i), &l.Picks[i].Look)
	}
}

func (st *zoneState) drop(slot string) {
	for k, s := range st.sources {
		if k == slot || len(k) > len(slot) && k[:len(slot)+1] == slot+"/" {
			s.close()
			delete(st.sources, k)
		}
	}
}

// Forget lets go of everything about a zone that's gone.
func (e *Engine) Forget(id string) {
	if st := e.zones[id]; st != nil {
		st.drop("cur")
		st.drop("old")
		delete(e.zones, id)
	}
	delete(e.lit, id)
	delete(e.used, id)
}

// Scene finds a scene, nil when there is none.
func (e *Engine) Scene(id string) *config.Scene {
	for i := range e.Cfg.Scenes {
		if e.Cfg.Scenes[i].ID == id {
			return &e.Cfg.Scenes[i]
		}
	}
	return nil
}

// ApplyScene plays a scene: zones it names take its looks; the rest, and the ones in keep, keep theirs. seconds nil =
// the scene's own fade; sync = Beat sync when the scene has none of its own (nil = as it is).
func (e *Engine) ApplyScene(id string, seconds *float64, keep map[string]bool, sync *beat.Settings) bool {
	sc := e.Scene(id)
	if sc == nil {
		return false
	}
	fade := sc.Fade
	if seconds != nil {
		fade = *seconds
	}
	e.sceneStart = e.timelineStart()
	for i := range e.Cfg.Zones {
		z := &e.Cfg.Zones[i]
		if l, ok := sc.Looks[z.ID]; ok && !keep[z.ID] {
			e.SetLook(z, l, fade, new(e.sceneStart))
		}
	}
	if sc.Beat != nil {
		e.Beat = *sc.Beat
	} else if sync != nil {
		e.Beat = *sync
	}
	e.Cfg.CurrentScene = sc.ID
	return true
}

// Show plays what XI Booking says: the scene, and the looks set by hand on top of it. restart = the scene begins now; a
// zone back from a look of its own joins in where the scene is.
func (e *Engine) Show(sc *config.Scene, restart bool, own map[string]config.Look, seconds float64) {
	if restart {
		e.sceneStart = e.timelineStart()
	}
	for i := range e.Cfg.Zones {
		z := &e.Cfg.Zones[i]
		if l, ok := own[z.ID]; ok {
			e.SetLook(z, l, seconds, nil)
		} else if sc != nil {
			e.Rejoin(z, sc, seconds)
		}
	}
	e.Cfg.CurrentScene = ""
	if sc != nil {
		e.Cfg.CurrentScene = sc.ID
	}
}

// Rejoin puts a zone back on the scene that's playing, where it is by now. false = the scene doesn't have it.
func (e *Engine) Rejoin(z *config.Zone, sc *config.Scene, seconds float64) bool {
	l, ok := sc.Looks[z.ID]
	if ok {
		e.SetLook(z, l, seconds, new(e.sceneStart))
	}
	return ok
}

// SetAutopilot starts it, or with no scenes stops it. New settings for the same scenes carry on where it was.
func (e *Engine) SetAutopilot(a Autopilot) {
	if a.Stops != nil {
		e.setPlaylist(a)
		return
	}
	a.Scenes = slices.DeleteFunc(slices.Clone(a.Scenes), func(id string) bool { return e.Scene(id) == nil })
	if len(a.Scenes) == 0 {
		e.Autopilot = nil
		return
	}
	a.Index, a.Beats = 0, 0
	a.Loops, a.BPM = min(max(a.Loops, 1), config.MaxLoops), min(max(a.BPM, 30), 300)
	if was := e.Autopilot; was != nil && was.Stops == nil {
		if i := slices.Index(a.Scenes, was.Scenes[was.Index]); i >= 0 {
			a.Index, a.Beats = i, was.Beats
		}
	}
	e.Autopilot = &a
}

func (e *Engine) setPlaylist(a Autopilot) {
	scenes, stops := a.Scenes, a.Stops
	a.Scenes, a.Stops = []string{}, []Stop{}
	for i, s := range stops[:min(len(stops), len(scenes))] {
		if e.Scene(scenes[i]) != nil && (s.Seconds > 0 || s.Beats > 0) {
			a.Scenes, a.Stops = append(a.Scenes, scenes[i]), append(a.Stops, s)
		}
	}
	if len(a.Stops) == 0 {
		e.Autopilot = nil
		return
	}
	at := func(id string) int { return slices.IndexFunc(a.Stops, func(s Stop) bool { return s.ID == id }) }
	a.Index, a.Seconds = max(0, at(a.From)), 0
	if was := e.Autopilot; was != nil && was.Stops != nil && was.Run == a.Run {
		if i := at(was.Stops[was.Index].ID); i >= 0 {
			a.Index = i
			if a.Scenes[i] == was.Scenes[was.Index] {
				a.Seconds = was.Seconds
			}
		} else {
			a.Index = min(was.Index, len(a.Stops)-1) // its block was taken out: on with what's there now
		}
	}
	e.Autopilot = &a
}

// BlockTime is how long the playlist's block has been on: seconds, or beats for one that counts them.
func (e *Engine) BlockTime() float64 {
	a := e.Autopilot
	if a == nil || a.Stops == nil {
		return 0
	}
	if a.Stops[a.Index].Seconds > 0 {
		return a.Seconds
	}
	// on the scene's own clock, so a block ends exactly where its timeline does
	return max(0, (e.beatClock-e.sceneStart)*beat.MotionBPM/60)
}

func (e *Engine) runPlaylist(dt float64) {
	a := e.Autopilot
	a.Seconds += dt
	s := a.Stops[a.Index]
	long := s.Seconds
	if long <= 0 {
		long = s.Beats
	}
	over := e.BlockTime() - long
	if over < -1e-6 || a.Once && a.Index == len(a.Stops)-1 {
		return
	}
	a.Index = (a.Index + 1) % len(a.Stops)
	a.Seconds = 0
	if s.Seconds > 0 {
		a.Seconds = max(0, over) // a list of times stays on time
	}
	e.ByItself(a.Keep)
	e.ApplyScene(a.Scenes[a.Index], nil, a.Keep, a.Beat)
}

// AutopilotStep is the scene Autopilot is on after so many beats of scene number index, and the beats it has had.
func AutopilotStep(index int, beats float64, loops, scenes int) (int, float64) {
	each := float64(loops * loopBeats)
	n := math.Floor(beats / each)
	return (index + int(n)) % scenes, beats - n*each
}

// runAutopilot goes on to the next scene when this one's time is up: counted on the DJ's beat when it's heard, else at
// the tapped tempo.
func (e *Engine) runAutopilot(dt float64) {
	var pos *float64
	if b, ok := e.Tracker.Beats(); ok {
		pos = &b
	}
	before := e.pilotPos
	e.pilotPos = pos
	a := e.Autopilot
	if a == nil {
		return
	}
	if a.Stops != nil {
		e.runPlaylist(dt)
		return
	}
	beats, heard := moved(before, pos)
	if !heard {
		beats = dt * a.BPM / 60
	}
	index, had := AutopilotStep(a.Index, a.Beats+beats, a.Loops, len(a.Scenes))
	a.Beats = had
	if index != a.Index {
		a.Index = index
		e.ByItself(a.Keep)
		e.ApplyScene(a.Scenes[index], nil, a.Keep, a.Beat)
	}
}
