// Package app is the whole lighting program: the engine, the connection to XI Booking, the light boxes, the DJ booth, the
// backup page and updates, in one loop.
package app

import (
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/boxes"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/keeper"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/link"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/page"
)

const (
	saveAfter    = 600 * time.Millisecond // several changes together are one save
	addressEvery = 10 * time.Second
	oldAppEvery  = 2 * time.Second
	askFor       = 2 * time.Second // how long a page waits for the loop
	maxStep      = 0.25            // seconds the patterns move in one go, at most
	stuck        = 250 * time.Millisecond
)

// Options is how it runs.
type Options struct {
	Root    string // the folder with the settings, the media folder and the versions
	Version string
	Send    bool      // send to the light boxes. Without it everything is worked out and nothing goes out
	Beat    io.Writer // told every second that the lights are fine (package keeper)
	Pages   bool      // serve the backup page and this PC's own page
}

// ErrRestart is what Run returns to be started again at once, as a new version.
var ErrRestart = errors.New("start again")

// djs is what's known about the DJ's players.
type djs struct {
	*beat.Booth
	*beat.Decks
}

type nowhere struct{}

func (nowhere) Send(string, int, []byte) {}
func (nowhere) End()                     {}

// App is the running program. Its fields belong to the loop; anyone else goes through ask.
type App struct {
	Options
	eng     *engine.Engine
	link    *link.Link
	net     *engine.ArtNet // nil = nothing is sent
	do      chan func()
	written chan error // what a save said
	updates *updates
	page    *page.Server

	saveAt  time.Time
	saving  bool
	saveErr string
	oldApp  bool   // the Python app is open: it has the lights
	problem string // the last one logged
	restart bool
}

// New reads the settings and sets everything up. Nothing is sent before Run.
func New(o Options) *App {
	a := &App{Options: o, do: make(chan func(), 64), written: make(chan error, 1)}
	cfg, note := config.Open(a.settings())
	if note != "" {
		log.Print(note)
	}
	engine.FFmpegDir = o.Root
	var net engine.Sender = nowhere{}
	if o.Send {
		a.net = engine.NewArtNet(cfg.BindIP)
		net = a.net
	}
	a.eng = engine.New(cfg, o.Root, net)
	return a
}

func (a *App) settings() string { return filepath.Join(a.Root, "xi_config.json") }

// ask runs f in the loop and waits for it; false = the loop is stuck or over.
func (a *App) ask(f func()) bool {
	done := make(chan struct{})
	late := time.NewTimer(askFor)
	defer late.Stop()
	select {
	case a.do <- func() { f(); close(done) }:
	case <-late.C:
		return false
	}
	select {
	case <-done:
		return true
	case <-late.C:
		return false
	}
}

func (a *App) tap(t link.Tap) bool {
	did := make(chan bool, 1)
	return a.ask(func() { did <- a.link.Tap(t) }) && <-did
}

func (a *App) look() any {
	p := make(chan *link.Page, 1)
	if !a.ask(func() { p <- a.link.Page() }) {
		return map[string]string{"error": "The lighting program isn't answering"}
	}
	return <-p
}

// Run plays until stop closes, or returns ErrRestart.
func (a *App) Run(stop <-chan struct{}) error {
	quit := make(chan struct{})
	var helpers sync.WaitGroup
	defer helpers.Wait()
	defer close(quit)
	defer a.eng.Close()
	watcher := boxes.New()
	helpers.Go(func() { watcher.Run(quit) })
	booth := beat.NewBooth(beat.NewDecks(a.eng.Tracker.Clock))
	players := djs{booth, booth.Decks}
	a.eng.Tracker.Also = booth.Decks.Beat
	helpers.Go(func() { a.eng.Tracker.Listen(quit) })
	helpers.Go(func() { booth.Run(quit) })
	helpers.Go(func() { a.eng.Tracker.ListenAbleton(quit) })
	a.link = link.New(a.eng, watcher, a.Version)
	a.link.Hear(players)
	defer a.link.Stop()
	a.updates = newUpdates(a)
	if a.Pages {
		a.page = page.New(a.look, a.tap)
		defer a.page.Configure(nil, "")
		pc, err := a.servePC()
		if err != nil {
			log.Print("this PC's own page: ", err)
		} else {
			defer pc.Close()
		}
	}
	a.oldApp = oldAppRunning()
	was := a.oldApp
	helpers.Go(func() { a.watchOldApp(quit, was) })
	log.Printf("version %s: %d zones at %d frames a second, sending: %v", a.Version, len(a.eng.Cfg.Zones), a.eng.Cfg.FPS, a.Send)

	last := time.Now()
	next, second := last, last
	var address time.Time
	frames := 0
	wait := time.NewTimer(0)
	defer wait.Stop()
	for {
		now := time.Now()
		if !a.oldApp {
			a.link.Tick()
			a.eng.Tick(min(now.Sub(last).Seconds(), maxStep))
			frames++
		}
		last = now
		if d := now.Sub(second); d >= time.Second {
			a.link.FPS = float64(frames) / d.Seconds()
			second, frames = now, 0
			if a.Beat != nil {
				fmt.Fprintln(a.Beat, keeper.Beat)
			}
			a.everySecond(now)
		}
		a.save(now)
		if a.Pages && now.Sub(address) >= addressEvery {
			address = now
			a.findAddress()
		}
		if a.restart {
			a.saveNow() // the boxes hold the look while the new version starts
			return ErrRestart
		}

		if next = next.Add(time.Second / time.Duration(a.eng.Cfg.FPS)); time.Since(next) > stuck {
			next = time.Now() // the PC was asleep or stuck: carry on from here instead of rushing to catch up
		}
		wait.Reset(time.Until(next))
		for waiting := true; waiting; {
			select {
			case <-stop:
				if !a.oldApp {
					a.eng.AllDark()
				}
				a.saveNow()
				return nil
			case f := <-a.do:
				f()
			case err := <-a.written:
				a.saved(err)
			case <-wait.C:
				waiting = false
			}
		}
	}
}

// everySecond is what doesn't need doing every frame.
func (a *App) everySecond(now time.Time) {
	if a.net != nil {
		a.net.Bind(a.eng.Cfg.BindIP)
		a.net.Sync = a.eng.Cfg.ArtSync && a.eng.Cfg.FPS <= engine.MaxSyncRate
	}
	if !a.oldApp {
		a.updates.tick(now)
	}
	if p := a.trouble(); p != a.problem {
		if a.problem = p; p != "" {
			log.Print(p)
		}
	}
	a.link.Problem = a.problem
}

// save writes what changed, a moment later and beside the loop.
func (a *App) save(now time.Time) {
	if a.link.Changed() && a.saveAt.IsZero() {
		a.saveAt = now.Add(saveAfter)
	}
	if !a.saveAt.IsZero() && now.After(a.saveAt) && !a.saving {
		a.saveAt, a.saving = time.Time{}, true
		s := a.snapshot()
		go func() { a.written <- s.Save(a.settings()) }()
	}
}

func (a *App) snapshot() *config.Config {
	s := a.eng.Cfg.Snapshot()
	s.LinkCache = a.link.Cache()
	return s
}

func (a *App) saved(err error) {
	a.saving, a.saveErr = false, ""
	if err != nil {
		a.saveErr = fmt.Sprintf("The settings can't be saved: %v", err)
		a.saveAt = time.Now().Add(addressEvery)
	}
}

func (a *App) saveNow() {
	if a.saving {
		a.saved(<-a.written)
	}
	if err := a.snapshot().Save(a.settings()); err != nil {
		log.Print("the settings can't be saved: ", err)
	}
}

// trouble is the one thing most worth knowing, "" = all is well.
func (a *App) trouble() string {
	if a.oldApp {
		return "The old Pattern Master is open on this PC, so it has the lights. Close it to go on here."
	}
	if a.saveErr != "" {
		return a.saveErr
	}
	if p := a.eng.Problem(); p != "" {
		return p
	}
	if a.page != nil {
		return a.page.Problem()
	}
	return ""
}

// findAddress puts the backup page on the PC's Wi-Fi address while a PIN is set.
func (a *App) findAddress() {
	pin, own, lighting := a.link.PIN(), a.eng.Cfg.LocalIP, a.eng.Cfg.BindIP
	go func() {
		ip := own
		if !page.Usable(ip, lighting) {
			ip = page.WiFi(lighting)
		}
		a.page.Configure(pin, ip)
		url := a.page.URL()
		a.ask(func() { a.link.LocalURL = url })
	}()
}

// watchOldApp steps aside while the Python app is open: it's the way back when something is wrong with this one, and two
// programs sending to one box make the lights flicker.
func (a *App) watchOldApp(quit <-chan struct{}, was bool) {
	every := time.NewTicker(oldAppEvery)
	defer every.Stop()
	for {
		select {
		case <-quit:
			return
		case <-every.C:
		}
		if is := oldAppRunning(); is != was && a.ask(func() { a.oldApp = is }) {
			was = is
		}
	}
}
