// Package link connects the lights to XI Booking (Lighting on staff phones).
//
// Pairing: this PC asks for a 6-digit code and shows it; someone types it on Lighting -> Setup; the PC gets its own key.
//
// After that the PC only ever calls out: it asks what should be playing (GET /device?v=), and reports its zones and
// boxes, cues it fired, taps on its own page and the version now on the lights (POST /device). A push service says the
// moment something changes; asking every few seconds carries on underneath.
//
// Tonight's cues are kept here and fire on this PC's clock, so they also fire when the internet is down.
//
// Everything that touches the engine runs on the caller's goroutine, in Tick. Requests run on their own and hand back
// what to do with the answer.
package link

import (
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/boxes"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/changes"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

const (
	pairPath   = "/api/public/lighting/pair"
	devicePath = "/api/public/lighting/device"
	mediaPath  = "/api/public/lighting/media"
	pushPath   = "/api/public/lighting/push-auth"

	statusEvery   = 30.0
	statusGap     = 2.0 // between two reports, however much changes
	addressEvery  = 30.0
	channelsEvery = 0.5
	retryAfter    = 15.0
	pairEvery     = 3.0
	pushRecheck   = 0.3 // an answer older than the version that was announced: ask again this soon...
	pushFor       = 3.0 // ...for this long
	clockOff      = 5.0 // this PC's clock is trusted for cues when it's this close to XI Booking's

	cueSoon = 15 * time.Minute // no restart for an update this close to a cue
)

// Modes and states.
const (
	Remote = "remote" // doing what XI Booking says
	Local  = "local"  // someone took over on this PC; XI Booking's changes wait

	Off     = "off"
	Pairing = "pairing"
	Paired  = "paired"
)

// Boxes is what the link needs to know about the light boxes.
type Boxes interface {
	Watch(ips []string)
	Health(ip string) string
	Report(ip string) boxes.Report
	Find(id string, addresses []string) boxes.Scan
	Stage(ports map[string][]int)
	Consoles() []boxes.Console
	Settled() bool
	TakeBack()
}

// Link is the connection. Its fields are for the goroutine that calls Tick.
type Link struct {
	eng     *engine.Engine
	boxes   Boxes
	version string // of this program
	now     func() time.Time
	server  server
	key     atomic.Value
	done    chan func() // answers, waiting for Tick
	addrs   func() []string

	Mode     string
	Status   string // Off, Pairing or Paired
	Message  string
	PairCode string
	pairKey  string
	pairNext float64
	pairBusy bool

	state   *State
	known   string // the version we have
	lastOK  float64
	applied int
	fresh   bool // something changed that should be saved
	Push    *Push

	syncing    bool
	syncAgain  bool
	nextSync   float64
	pushed     int
	pushUntil  float64
	reports    []*report
	reportN    int // how many there have been
	reporting  bool
	seq        int
	sending    bool // a status report is out
	dirty      bool // something changed that XI Booking should hear
	nextStatus float64
	lastStatus float64

	channelsOut  bool
	channelsNext float64
	channelsSeq  int64
	pilotScene   string // the scene Autopilot is on, with the block of a playlist

	serverClock func(mono float64) time.Time // XI Booking's time, nil until it has answered
	cueCheck    time.Time
	cueMono     float64
	fired       map[string]bool
	quick       quick

	media       wanted
	songs       songs
	extraIPs    []string
	watched     []string
	nextWatch   float64
	addresses   []string
	nextAddress float64
	testID      string
	press       map[string]string // zone id -> the last time a person started it
	lampID      map[string]string // zone id -> the last lamp command done
	tapID       string            // the tapped tempo followed now
	scanAsked   string
	scan        *boxes.Scan
	consoles    []boxes.Console // who has the stage
	goneDone    string          // the last "console is unplugged" done

	// Set by the program around it, for the status report.
	FPS           float64
	LocalURL      string
	UpdateMessage string
	UpdateAt      time.Time
	Problem       string

	said   changes.Log
	unable string // why the last request to XI Booking failed, "" = it didn't
}

// New comes back where it was when the program stopped.
func New(eng *engine.Engine, b Boxes, version string) *Link {
	l := &Link{eng: eng, boxes: b, version: version, now: time.Now, done: make(chan func(), 64), addrs: boxes.Addresses,
		Mode: Remote, Status: Off, dirty: true, fired: map[string]bool{}, media: newWanted(), songs: newSongs(eng.Dir), lastOK: math.Inf(-1), lastStatus: math.Inf(-1)}
	l.server = &web{url: eng.Cfg.BookingURL, version: version}
	l.Push = NewPush(func(socket, channel string) (string, error) {
		return l.server.sign(l.token(), socket, channel)
	}, func(v int) { l.done <- func() { l.announced(v) } })
	l.start()
	return l
}

// token is this PC's key, also for the push connection's goroutine.
func (l *Link) token() string {
	t, _ := l.key.Load().(string)
	return t
}

func (l *Link) setToken(t string) { l.key.Store(t) }

func (l *Link) start() {
	l.cueCheck, l.cueMono, l.channelsSeq = l.now(), l.eng.Mono(), l.now().Unix()
	l.setToken(l.eng.Cfg.BookingToken)
	if l.eng.Cfg.BookingToken == "" {
		return
	}
	l.Status = Paired
	if s := savedState(l.eng.Cfg.LinkCache); s != nil {
		l.keep(s)
		// what someone was holding or looking at, and setting-up steps from before the restart, are over
		s.Test, s.Aiming, s.Flash, s.Watch, s.Lamps = nil, nil, nil, nil, nil
		if s.Songs != nil {
			s.Songs.Play = nil // where it was isn't known; the first answer says
		}
		l.goneDone = s.ConsoleGone.id() // another console may be there by now
		l.apply(true)
		l.tapID = "" // the tempo is right, the beat's place comes with the first answer
		l.media.list(l, s.Media)
		l.Push.Configure(s.Push)
	}
}

// keep makes s the state, also in the settings file.
func (l *Link) keep(s *State) {
	l.state = s
	l.eng.Cfg.LinkCache = s
	l.fresh = true
}

// Changed says whether the settings should be saved, once.
func (l *Link) Changed() bool {
	c := l.fresh
	l.fresh = false
	return c
}

// changed is something that must be saved and reported.
func (l *Link) changed() { l.fresh, l.dirty = true, true }

// do runs work off the caller's goroutine; what it returns runs in the next Tick.
func (l *Link) do(work func() func()) {
	go func() { l.done <- work() }()
}

// Tick takes in the answers and sends what's due. Call it often: a tap on a phone is on the lights at the next one.
func (l *Link) Tick() {
	for more := true; more; {
		select {
		case f := <-l.done:
			f()
		default:
			more = false
		}
	}
	t := l.eng.Mono()
	switch l.Status {
	case Pairing:
		l.pair(t)
	case Paired:
		l.sendReport(t)
		l.sendStatus(t)
		l.sendChannels(t)
		l.media.fetch(l, t)
		l.fetchSongs(t)
		if t >= l.nextSync {
			l.sync()
		}
		if t >= l.nextAddress {
			l.nextAddress = t + addressEvery
			l.do(func() func() {
				got := l.addrs()
				return func() {
					l.dirty = l.dirty || fmt.Sprint(got) != fmt.Sprint(l.addresses)
					l.addresses = got
				}
			})
		}
	}
	if t >= l.nextWatch {
		l.nextWatch = t + 0.25
		l.boxes.Watch(l.boxIPs())
		l.stepAside()
	}
	l.fireCues(l.cueNow())
	l.followSongs()
	if on := l.pilotOn() + l.block(); on != l.pilotScene {
		l.pilotScene = on // a playlist can have the same scene twice in a row
		l.keepBlock()
		l.changed()
	}
}

// ---- pairing

// StartPairing asks for a code.
func (l *Link) StartPairing() {
	l.Status, l.PairCode, l.pairKey, l.pairNext = Pairing, "", "", 0
	l.Message = "Asking XI Venue Management for a code."
}

// CancelPairing goes back to how it was.
func (l *Link) CancelPairing() {
	l.Status, l.PairCode, l.Message = Off, "", ""
	if l.eng.Cfg.BookingToken != "" {
		l.Status = Paired
	}
}

func (l *Link) pair(t float64) {
	if l.pairBusy || t < l.pairNext {
		return
	}
	l.pairBusy = true
	key := l.pairKey
	l.do(func() func() {
		a, err := l.server.pair(key)
		return func() {
			l.pairBusy = false
			if l.Status == Pairing && l.pairKey == key { // not cancelled or started again meanwhile
				l.pairAnswer(a, err)
			}
		}
	})
}

func (l *Link) pairAnswer(a pairAnswer, err error) {
	t := l.eng.Mono()
	l.pairNext = t + pairEvery
	switch {
	case err != nil:
		l.trouble(err)
		l.pairNext = t + retryAfter
	case l.pairKey == "":
		l.pairKey, l.PairCode = a.Key, a.Code
		if a.Minutes == 0 {
			a.Minutes = 15
		}
		l.Message = fmt.Sprintf("Type %s on XI Venue Management, Lighting, Setup (good for %d minutes).", l.PairCode, a.Minutes)
	case a.State == "connected" && a.Token != "":
		cfg := l.eng.Cfg
		cfg.BookingToken, cfg.ScenesSent = a.Token, false
		l.setToken(a.Token)
		l.Status, l.PairCode, l.pairKey = Paired, "", ""
		l.known, l.applied, l.pushed = "", 0, 0 // another venue's count starts over
		l.reports, l.nextSync, l.nextStatus = nil, 0, 0
		l.forgetSongs()
		l.Message = "Connected to XI Venue Management."
		log.Print("connected to XI Venue Management")
		l.changed()
	case a.State == "expired":
		l.CancelPairing()
		l.Message = "The code ran out. Start again for a new one."
	}
}

// Unpair forgets XI Booking. The lights keep what they show.
func (l *Link) Unpair() {
	l.disconnect("Not connected to XI Venue Management.")
	cfg := l.eng.Cfg
	cfg.LinkCache, cfg.ScenesSent = map[string]any{}, false
	l.state = nil
	l.eng.SetAutopilot(engine.Autopilot{})
	l.eng.HandedOver, l.eng.Flash, l.eng.Watch = false, nil, nil
	l.tapID = ""
	l.eng.Tracker.Tap(0, 0) // nobody could change it any more
}

func (l *Link) disconnect(why string) {
	l.Push.Configure(nil)
	l.eng.Cfg.BookingToken = ""
	l.setToken("")
	l.reports, l.Status, l.Message = nil, Off, why
	l.fresh = true
}

// ---- what should be playing

// announced is the push service saying there's a new version.
func (l *Link) announced(v int) {
	if l.Status != Paired || l.state != nil && v <= l.state.number() {
		return
	}
	l.pushed = max(l.pushed, v)
	l.pushUntil = l.eng.Mono() + pushFor
	l.syncAgain = l.syncing
	l.sync()
}

// sync asks for the state. While a cue or a tap hasn't been recorded yet XI Booking's state is older than the lights,
// so it isn't asked for.
func (l *Link) sync() {
	if l.syncing || len(l.reports) > 0 {
		return
	}
	l.syncing = true
	known, token, n := l.known, l.token(), l.reportN
	l.do(func() func() {
		clock := l.eng.Tracker.Clock
		asked := clock()
		s, err := l.server.sync(token, known)
		if err == nil {
			at := (asked + clock()) / 2 // half the round trip was the answer's way here
			if s.Tempo != nil {
				s.beatAt = at - s.Tempo.SinceBeatMS/1000
			}
			if s.Songs != nil && s.Songs.Play != nil {
				s.Songs.Play.at = at - s.Songs.Play.SinceMS/1000
			}
		}
		return func() {
			l.syncing = false
			if token != l.token() {
				return // disconnected or connected again meanwhile
			}
			if err == nil && n != l.reportN {
				l.nextSync = 0 // asked before a cue or a tap that's on the lights now: it would undo that
			} else {
				l.synced(s, err)
			}
			if l.syncAgain {
				l.syncAgain, l.nextSync = false, 0
			}
		}
	})
}

func (l *Link) synced(s *State, err error) {
	t := l.eng.Mono()
	if err != nil {
		l.trouble(err)
		l.nextSync = t + retryAfter
		return
	}
	l.lastOK, l.unable = t, ""
	l.Message = "Connected to XI Venue Management."
	every := s.PollSeconds
	if every == 0 {
		every = 10
	}
	l.nextSync = t + max(1, every)
	if s.Changed {
		l.Push.Configure(s.Push)
		l.known = s.Version
		l.keep(s)
		l.apply(false)
		l.media.list(l, s.Media)
		l.findBoxes(s.FindBoxes)
	}
	if l.pushed > l.state.version() && t < l.pushUntil {
		l.nextSync = t + pushRecheck // announced before XI Booking's own write could be read
	}
}

func (s *State) version() int {
	if s == nil {
		return 0
	}
	return s.number()
}

// trouble is a request that failed.
func (l *Link) trouble(err error) {
	if errors.Is(err, errUnknownKey) {
		if l.Status == Paired {
			log.Print("XI Venue Management no longer knows this PC")
			l.disconnect("XI Venue Management no longer knows this PC. Connect it again.")
		}
		return
	}
	l.unable = err.Error()
	l.Message = fmt.Sprintf("Can't reach XI Venue Management (%v). The lights keep their last look.", err)
}

// SetUpdate is the latest word on updates, for XI Booking's Set up page.
func (l *Link) SetUpdate(message string) {
	if message != l.UpdateMessage {
		l.UpdateMessage, l.UpdateAt, l.dirty = message, l.now(), true
		log.Print("updates: ", message)
	}
}

// Watch puts what became different in the log. Call it every second or so.
func (l *Link) Watch() {
	if l.Status == Paired {
		why := l.unable
		if why != "" {
			why = "can't be reached: " + why
		}
		l.said.Say("XI Venue Management", why)
		l.said.Say("instant updates from XI Venue Management", l.Push.Problem())
	}
	off := ""
	if l.clockError().Abs() >= 45*time.Second {
		off = "wrong, so scheduled scenes go by XI Venue Management's time"
	}
	l.said.Say("this PC's clock", off)
	l.said.Say("who has the stage", l.Console())
	for _, ip := range l.boxIPs() {
		health := l.boxes.Health(ip)
		if health == "answering" {
			health = ""
		}
		if health != "unknown" {
			l.said.Say("light box "+ip, health)
		}
	}
}

// Save has the settings saved soon.
func (l *Link) Save() { l.fresh = true }

// Stop ends the push connection.
func (l *Link) Stop() { l.Push.Configure(nil) }

// BoxReports is every box's report. What it returns may run anywhere: it takes a moment.
func (l *Link) BoxReports() func() []boxes.Report {
	b, ips := l.boxes, l.boxIPs()
	return func() []boxes.Report {
		out := []boxes.Report{}
		for _, ip := range ips {
			out = append(out, b.Report(ip))
		}
		return out
	}
}

// Busy says why this is no time to restart for an update, "" = nothing is going on.
func (l *Link) Busy() string {
	if l.state != nil {
		if t, err := time.Parse(time.RFC3339, l.state.ShowUntil); err == nil && l.cueNow().Before(t) {
			return "a show is on until " + t.Local().Format("3:04 PM")
		}
	}
	if l.eng.Tracker.Performing() {
		return "music is playing"
	}
	if l.eng.Song != nil {
		return "a song light show is on"
	}
	if at, ok := l.NextCue(); ok && at.Sub(l.cueNow()) < cueSoon {
		return "a scheduled scene starts at " + at.Local().Format("3:04 PM")
	}
	if l.eng.Test != nil && l.eng.Clock() < l.eng.Test.Until || l.eng.Aim != nil && l.eng.Clock() < l.eng.Aim.Until {
		return "someone is testing the lights"
	}
	return ""
}

// Cache is a copy of the last state, to save from another goroutine: what's in it is only ever replaced whole.
func (l *Link) Cache() any {
	if l.state == nil {
		return l.eng.Cfg.LinkCache
	}
	s := *l.state
	return &s
}

// Request is the last Check for update from XI Booking, "" = none.
func (l *Link) Request() string {
	if l.Status != Paired || l.state == nil || l.state.UpdateCheck == nil {
		return ""
	}
	return cut(l.state.UpdateCheck.ID, 60)
}

// PIN is for the local page, nil = off.
func (l *Link) PIN() *PIN {
	if l.Status != Paired || l.state == nil {
		return nil
	}
	return l.state.Local
}

// NextCue is when the next cue is due: nothing should be restarted shortly before it.
func (l *Link) NextCue() (at time.Time, ok bool) {
	now := l.cueNow()
	for _, c := range l.cues() {
		if c.at.After(now) && !l.held(c.at) {
			return c.at, true
		}
	}
	return at, false
}

// findBoxes searches once per request, in local mode too: it only asks who's there.
func (l *Link) findBoxes(r *Request) {
	if r == nil || r.ID == "" || r.ID == l.scanAsked {
		return
	}
	id := cut(r.ID, 60)
	l.scanAsked = r.ID
	l.do(func() func() {
		got := l.boxes.Find(id, l.addrs())
		return func() {
			got.At = stamp(l.now())
			l.scan = &got
			l.dirty, l.nextStatus = true, 0 // someone is waiting for the answer
		}
	})
}

// GoRemote hands the lights back to XI Booking.
func (l *Link) GoRemote() {
	l.Mode = Remote
	l.dirty = true
	if l.state != nil {
		l.state.Flash, l.state.Watch = nil, nil // long over
		l.apply(true)
	}
}

func (l *Link) boxIPs() []string {
	var out []string
	seen := map[string]bool{"": true}
	add := func(ip string) {
		if !seen[ip] && len(out) < boxes.Max {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	for i := range l.eng.Cfg.Zones {
		if z := &l.eng.Cfg.Zones[i]; z.Enabled && z.Problem() == "" {
			add(z.IP)
		}
	}
	slices.Sort(out)
	for _, ip := range l.extraIPs {
		add(ip)
	}
	return out
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

// Summary is one line about the connection.
func (l *Link) Summary() string {
	switch l.Status {
	case Off:
		return "XI Venue Management: not connected"
	case Pairing:
		if l.PairCode == "" {
			return "XI Venue Management: getting a code"
		}
		return "XI Venue Management: waiting for code " + l.PairCode
	}
	s := "XI Venue Management: offline, keeping the last look"
	if l.eng.Mono()-l.lastOK < 60 {
		s = "XI Venue Management: online"
	}
	if l.Push.Connected() {
		s += ", instant updates on"
	}
	if l.Mode == Local {
		s += ", local control"
	}
	if off := l.clockError(); math.Abs(off.Seconds()) >= 45 {
		s += fmt.Sprintf(", this PC's clock is off by %v: cues go by XI Venue Management's time", off.Round(time.Second))
	}
	return s
}
