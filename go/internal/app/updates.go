package app

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/keeper"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/update"
)

const (
	updateRetry = 30 * time.Minute
	maxInstalls = 3 // tries a day: a bad build or a poor connection
	dayFormat   = "2006-01-02"
)

// updates looks for a new version once a day, and when someone in XI Booking asks. A new version is fetched and tested
// at once, but only takes over when nothing is going on in the room.
type updates struct {
	app    *App
	source *update.Source

	busy    bool
	retryAt time.Time
	tries   int
	ready   string // a version that's waiting for a quiet moment
	program string // where it is
}

func newUpdates(a *App) *updates {
	u := &updates{app: a, source: update.GitHub()}
	if note := keeper.Read(a.Root).Note; note != "" {
		u.say("%s", note)
	}
	return u
}

func (u *updates) say(format string, a ...any) { u.app.link.SetUpdate(fmt.Sprintf(format, a...)) }

func (u *updates) tick(now time.Time) {
	if u.app.Version == "dev" {
		return
	}
	cfg := u.app.eng.Cfg
	switch id := u.app.link.Request(); {
	case u.busy:
	case id != "" && id != cfg.UpdateCheckDone:
		cfg.UpdateCheckDone = id // first: one press is one try, whatever happens
		u.app.link.Save()
		u.check()
	case u.ready != "":
		u.install()
	case cfg.AutoUpdate && now.Hour() >= cfg.UpdateHour && cfg.LastUpdateCheck != now.Format(dayFormat) && now.After(u.retryAt):
		u.check()
	}
}

func (u *updates) checkedToday() {
	u.tries = 0
	u.app.eng.Cfg.LastUpdateCheck = time.Now().Format(dayFormat)
	u.app.link.Save()
}

// check looks, downloads and tests, all beside the loop.
func (u *updates) check() {
	u.busy = true
	u.say("Checking for updates.")
	root, running := u.app.Root, u.app.Version
	then := func(f func()) { u.app.do <- f }
	go func() {
		r, err := u.source.Latest()
		if err != nil {
			then(func() {
				u.busy, u.retryAt = false, time.Now().Add(updateRetry)
				u.say("Couldn't check for updates: %v. It tries again in 30 minutes.", err)
			})
			return
		}
		bad := keeper.IsBad(root, r.Version)
		if bad || r.Version == running {
			then(func() {
				u.busy = false
				u.checkedToday()
				if bad {
					u.say("The newest version (%.7s) was tried before and didn't hold up. This one stays.", r.Version)
				} else {
					u.say("Up to date (checked %s).", time.Now().Format("3:04 PM"))
				}
			})
			return
		}
		then(func() { u.say("Downloading and testing %.7s.", r.Version) })
		program, err := u.source.Fetch(r, filepath.Join(root, "download"))
		then(func() {
			u.busy = false
			if err == nil {
				u.checkedToday()
				u.ready, u.program = r.Version, program
				return
			}
			again := "It tries again in 30 minutes."
			u.retryAt = time.Now().Add(updateRetry)
			if u.tries++; u.tries >= maxInstalls {
				u.checkedToday()
				again = "It tries again tomorrow."
			}
			u.say("Update not installed: %v. %s", err, again)
		})
	}()
}

func (u *updates) install() {
	if why := u.app.link.Busy(); why != "" {
		u.say("Version %.7s is ready. It waits, because %s.", u.ready, why)
		return
	}
	version := u.ready
	u.ready = ""
	err := keeper.Install(u.app.Root, version, u.program)
	os.RemoveAll(filepath.Dir(u.program))
	if err != nil {
		u.say("Update not installed: %v.", err)
		return
	}
	log.Print("starting again as version ", version)
	u.app.restart = true
}
