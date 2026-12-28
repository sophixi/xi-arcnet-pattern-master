// xi-lighting is the Go version of XI Pattern Master, without a window. Stage 1: it plays what's in the Python app's
// settings file (which it only ever reads) and hears the DJ booth, but isn't connected to XI Booking yet.
//
// Never run it beside the Python app with -send: two programs sending to one box make the lights flicker.
package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

type nowhere struct{}

func (nowhere) Send(string, int, []byte) {}
func (nowhere) End()                     {}

func main() {
	path := flag.String("config", "xi_config.json", "the settings file")
	send := flag.Bool("send", false, "send to the light boxes; without it everything is worked out and nothing goes out")
	flag.Parse()
	if err := run(*path, *send); err != nil {
		log.Fatal(err)
	}
}

func run(path string, send bool) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	var net engine.Sender = nowhere{}
	if send {
		net = engine.NewArtNet(cfg.BindIP)
	}
	e := engine.New(cfg, filepath.Dir(path), net)
	defer e.Close()
	stop := make(chan struct{})
	defer close(stop)
	go e.Tracker.Listen(stop)

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt)
	log.Printf("%d zones at %d frames a second, sending: %v", len(cfg.Zones), cfg.FPS, send)
	report := time.NewTicker(10 * time.Second)
	defer report.Stop()

	step := time.Second / time.Duration(cfg.FPS)
	last := time.Now()
	next := last
	var frames int
	var busy time.Duration
	problem := ""
	for {
		start := time.Now()
		e.Tick(min(start.Sub(last).Seconds(), 0.25))
		last = start
		busy += time.Since(start)
		frames++
		if next = next.Add(step); time.Since(next) > 250*time.Millisecond {
			next = time.Now() // the computer was asleep or stuck: carry on from here instead of rushing to catch up
		}
		if p := e.Problem(); p != problem {
			problem = p
			log.Print(p)
		}
		select {
		case <-quit:
			e.AllDark()
			return nil
		case <-report.C:
			log.Printf("%.1f frames a second, %.2f ms each, %d universes", float64(frames)/10, busy.Seconds()*1000/float64(frames), e.Sent)
			frames, busy = 0, 0
		case <-time.After(time.Until(next)):
		}
	}
}
