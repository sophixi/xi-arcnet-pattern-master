package link

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/boxes"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

// knows is what this version can do, for XI Booking to say "update the lighting PC first" instead of trying.
var knows = []string{"timeline", "wide", "lights", "flash", "autopilot", "channels", "handover", "consoles", "tempo", "songs", "songplay", "playlist", "cuelist", "remote", "deadzones", "lamps", "byhand", "motion"}

// XI Booking reads this much and no more (its src/lib/lighting.ts MAX_ZONES and MAX_MEDIA, and the route's MAX_BODY).
const (
	maxZones = 256
	maxFiles = 300
	maxBody  = 390_000
)

// status is what this PC tells XI Booking about itself.
type status struct {
	Mode       string          `json:"mode"`
	AppVersion string          `json:"appVersion"`
	Knows      []string        `json:"knows"`
	FPS        int             `json:"fps"`
	SceneID    string          `json:"sceneId"`
	Playlist   *playlistStatus `json:"playlist"`
	Blackout   bool            `json:"blackout"`
	Zones      []zoneStatus    `json:"zones"`
	Boxes      []boxes.Report  `json:"boxes"`
	Media      []string        `json:"media"`
	Consoles   []consoleStatus `json:"consoles"`
	Beat       struct {
		Heard bool    `json:"heard"`
		BPM   float64 `json:"bpm"`
		Deck  int     `json:"deck"`
	} `json:"beat"`
	Update struct {
		CheckID string `json:"checkId"`
		Message string `json:"message"`
		At      string `json:"at"`
	} `json:"update"`
	Push struct {
		Connected bool   `json:"connected"`
		Since     string `json:"since"`
	} `json:"push"`
	Songs    songStatus `json:"songs"`
	LocalURL string     `json:"localUrl"`
	Problem  string     `json:"problem"` // the one thing most worth knowing, "" = all is well
	Applied  struct {
		Version int `json:"version"`
	} `json:"applied"`
	SetupDone   []string       `json:"setupDone"`
	Settings    map[string]any `json:"settings"`
	Addresses   []string       `json:"addresses"`
	Scan        *boxes.Scan    `json:"scan,omitempty"`
	LocalScenes []localScene   `json:"localScenes,omitzero"`

	boxIPs []string
	folder string
}

// playlistStatus is the block that's on, and for how long: seconds, or beats for a block that counts them.
type playlistStatus struct {
	ID    string  `json:"id"`
	Run   string  `json:"run"`
	Block string  `json:"block"`
	Into  float64 `json:"into"`
}

// consoleStatus is a console that has the stage. IP "" = only the box noticed it, so somebody has to say when it's gone.
type consoleStatus struct {
	IP    string   `json:"ip"`
	Name  string   `json:"name"`
	Boxes []string `json:"boxes"` // the ones nothing is sent to meanwhile
	Since string   `json:"since"`
}

type zoneStatus struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Area      string         `json:"area"`
	Enabled   bool           `json:"enabled"`
	WhiteOnly bool           `json:"whiteOnly"`
	Fixtures  string         `json:"fixtures"`
	IP        string         `json:"ip"`
	Rows      int            `json:"rows"`
	Cols      int            `json:"cols"`
	Universes string         `json:"universes"`
	Box       string         `json:"box"`
	Look      config.Look    `json:"look"`
	Source    string         `json:"source"`
	Setup     map[string]any `json:"setup"`
}

// localScene is a scene made on this PC before it was connected, offered to XI Booking once.
type localScene struct {
	ID       string                 `json:"id"`
	Name     string                 `json:"name"`
	Fade     float64                `json:"fadeSeconds"`
	RenterOK bool                   `json:"renterOk"`
	Looks    map[string]config.Look `json:"looks"`
}

// status gathers what only the engine's goroutine may read; finish adds what takes a moment.
func (l *Link) status() *status {
	e, cfg := l.eng, l.eng.Cfg
	s := &status{Mode: l.Mode, AppVersion: l.version, Knows: knows, FPS: int(math.Round(l.FPS)), SceneID: cfg.CurrentScene,
		Blackout: e.Blackout, Zones: []zoneStatus{}, Consoles: []consoleStatus{}, Songs: l.songs.now, LocalURL: l.LocalURL, Problem: cut(l.Problem, 200), SetupDone: append([]string{}, cfg.SetupDone...),
		Settings: cfg.Settings(), Addresses: l.addresses[:min(len(l.addresses), 8)], Scan: l.scan,
		boxIPs: l.boxIPs(), folder: e.MediaDir()}
	if s.Addresses == nil {
		s.Addresses = []string{}
	}
	for i := range cfg.Zones[:min(len(cfg.Zones), maxZones)] {
		z := &cfg.Zones[i]
		ports := engine.Universes(z)
		name := config.PortName(ports[0])
		if n := len(ports); n > 1 {
			name += " to " + config.PortName(ports[n-1])
		}
		health := "unknown"
		if z.Enabled {
			health = l.boxes.Health(z.IP)
		}
		s.Zones = append(s.Zones, zoneStatus{z.ID, z.Name, z.Area, z.Enabled, z.WhiteOnly(),
			fmt.Sprintf("%d × %d ch (%s)", z.Rows*z.Cols, len(z.Layout), z.Layout), z.IP, z.Rows, z.Cols, name, health,
			z.Look.Plain(), z.Source, z.Setup()})
	}
	if b := l.block(); b != "" && l.state != nil && l.state.Playlist != nil {
		s.Playlist = &playlistStatus{l.state.Playlist.ID, l.run(), b, math.Round(e.BlockTime()*10) / 10}
	}
	for _, c := range l.consoles {
		s.Consoles = append(s.Consoles, consoleStatus{c.IP, c.Name, c.Boxes, stamp(c.Since)})
	}
	s.Beat.Heard, s.Beat.BPM, s.Beat.Deck = e.Tracker.Heard()
	s.Update.CheckID, s.Update.Message = cfg.UpdateCheckDone, cut(l.UpdateMessage, 200)
	if !l.UpdateAt.IsZero() {
		s.Update.At = stamp(l.UpdateAt)
	}
	if at := l.Push.Since(); !at.IsZero() {
		s.Push.Connected, s.Push.Since = true, stamp(at)
	}
	s.Applied.Version = l.applied
	s.Settings["play"] = e.Playing()
	s.Settings["media_folder"] = cut(cfg.MediaFolder, 200)
	s.Settings["booking_url"] = cut(cfg.BookingURL, 200)
	if !cfg.ScenesSent {
		s.LocalScenes = []localScene{}
		for _, sc := range cfg.Scenes {
			s.LocalScenes = append(s.LocalScenes, localScene{sc.ID, sc.Name, sc.Fade, sc.RenterOK, sc.Looks})
		}
	}
	return s
}

// finish may run anywhere.
func (s *status) finish(b Boxes) {
	s.Boxes, s.Media = []boxes.Report{}, []string{}
	for _, ip := range s.boxIPs {
		s.Boxes = append(s.Boxes, b.Report(ip))
	}
	for _, path := range engine.ScanMedia(s.folder) {
		if len(s.Media) < maxFiles {
			s.Media = append(s.Media, filepath.Base(path))
		}
	}
	if s.LocalScenes != nil {
		if b, err := json.Marshal(s); err == nil && len(b) > maxBody {
			s.LocalScenes = nil // XI Booking would refuse the whole report
		}
	}
}

func (l *Link) sendStatus(t float64) {
	if l.sending || t < l.nextStatus || !l.dirty && t-l.lastStatus < statusEvery {
		return
	}
	l.sending, l.dirty = true, false // anything that changes from here on goes in the next one
	l.nextStatus = t + statusGap
	s, token := l.status(), l.token()
	l.do(func() func() {
		s.finish(l.boxes)
		err := l.server.post(token, map[string]any{"status": s})
		return func() {
			l.sending = false
			if l.Status != Paired || token != l.token() {
				return
			}
			t := l.eng.Mono()
			if err != nil {
				l.trouble(err)
				l.dirty, l.nextStatus = true, t+retryAfter
				return
			}
			l.lastOK, l.lastStatus = t, t
			if !l.eng.Cfg.ScenesSent {
				l.eng.Cfg.ScenesSent, l.fresh = true, true
			}
		}
	})
}

// sendChannels is the live channel view: twice a second, what went out since the last time.
func (l *Link) sendChannels(t float64) {
	e := l.eng
	if e.Watch == nil || len(e.WatchFrames) == 0 || l.channelsOut || t < l.channelsNext {
		return
	}
	l.channelsNext, l.channelsOut = t+channelsEvery, true
	l.channelsSeq++
	frames := make([]string, len(e.WatchFrames))
	for i, f := range e.WatchFrames {
		frames[i] = base64.StdEncoding.EncodeToString(f)
	}
	e.WatchFrames = nil
	body := map[string]any{"channels": map[string]any{"ip": e.Watch.IP, "port": e.Watch.Port, "seq": l.channelsSeq, "frames": frames}}
	token := l.token()
	l.do(func() func() {
		l.server.post(token, body) // one that's lost isn't sent again
		return func() { l.channelsOut = false }
	})
}
