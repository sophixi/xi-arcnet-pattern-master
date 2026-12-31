package link

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/song"
)

const (
	songsPath  = "/api/public/lighting/songs/device"
	songFolder = "songs"
	songList   = "list.json"
	songsReady = 4    // shows kept in memory
	sameTempo  = 0.03 // a track further than this from its show's tempo is another track
)

// Players is what the link needs to know about the DJ's players.
type Players interface {
	Follow(on bool)
	Problem() string
	Players() []beat.Player
	Lead(nudge float64) (beat.Playing, bool)
	Stick(beat.Slot) (beat.Stick, bool)
}

// SongsIn is the song light shows' part of the state.
type SongsIn struct {
	On      bool     `json:"on"`      // the stage follows the DJ's players
	Version int      `json:"version"` // another one = there's something to fetch
	Play    *PlayIn  `json:"play,omitempty"`
	StayOut []string `json:"stayOut,omitempty"` // zones that take no part
}

// PlayIn is a show started by hand, for players that can't say what they play.
type PlayIn struct {
	ID      string  `json:"id"` // a new one for every start, and for every tap that puts it right
	SongID  string  `json:"songId"`
	Beat    float64 `json:"beat"`    // it was on this beat...
	SinceMS float64 `json:"sinceMs"` // ...this long ago
	BPM     float64 `json:"bpm"`     // as the DJ plays it; 0 = the song's own tempo

	at float64 // that moment on the tracker's clock
}

// songsAnswer is every show there is, and what's on each stick.
type songsAnswer struct {
	Version int `json:"version,omitempty"` // of the list, as saved here
	Songs   []struct {
		SongID  string `json:"songId"`
		Version int    `json:"version"`
	} `json:"songs"`
	Sticks []struct {
		Name      string `json:"name"`
		CreatedAt string `json:"createdAt"`
		Tracks    []struct {
			TrackID uint32  `json:"trackId"`
			PlusID  *uint32 `json:"plusId"`
			SongID  string  `json:"songId"`
			Offset  float64 `json:"beatOffset"`
		} `json:"tracks"`
	} `json:"sticks"`
}

type stickTrack struct {
	song   string
	offset float64 // added to the player's beat to get the show's
}

type stickTracks struct{ classic, plus map[uint32]stickTrack }

// songs keeps the shows on this PC, so they play without the internet, and finds the one for what's playing.
type songs struct {
	folder  string
	have    int            // the version of the list below, -1 = none yet
	list    map[string]int // song -> its show's version
	sticks  map[beat.Stick]stickTracks
	missing []string // shows still to fetch
	busy    bool
	opened  bool // what was saved here has been read
	next    float64
	turn    int // goes up when everything is forgotten, so late answers don't count

	ready   map[string]*song.Show
	order   []string // of ready, the latest used last
	reading map[string]bool
	needed  string // the one wanted right now

	play     *PlayIn
	playDone string // the last one that came to its end
	stayOut  map[string]bool
	on       bool
	want     int

	now     songStatus
	players Players
}

// songStatus is for XI Booking: what plays, or why nothing does.
type songStatus struct {
	SongID  string `json:"songId"` // "" = no show is on
	ByHand  bool   `json:"byHand"`
	Deck    int    `json:"deck"`
	Missing int    `json:"missing"` // shows still on their way to this PC
	Problem string `json:"problem"`

	Players []beat.Player `json:"players"` // the DJ's, that say what they play
}

func newSongs(dir string) songs {
	return songs{folder: filepath.Join(dir, songFolder), have: -1, want: -1, ready: map[string]*song.Show{}, reading: map[string]bool{}}
}

// Hear connects the DJ's players.
func (l *Link) Hear(p Players) { l.songs.players = p }

// applySongs takes in the state. A show that was started by hand and is still the same one keeps its place.
func (l *Link) applySongs(in *SongsIn) {
	s := &l.songs
	if in == nil { // an older XI Booking
		s.on, s.play, s.stayOut, s.want = false, nil, nil, -1
		return
	}
	s.on, s.want = in.On, in.Version
	s.stayOut = map[string]bool{}
	for _, id := range in.StayOut {
		s.stayOut[id] = true
	}
	switch p := in.Play; {
	case p == nil || !song.UsableID(p.SongID) || p.ID == "" || p.ID == s.playDone:
		s.play = nil
	case s.play == nil || s.play.ID != p.ID:
		s.play = p
	}
}

// forgetSongs is for another XI Booking: its shows can have the same ids and versions.
func (l *Link) forgetSongs() {
	was := l.songs
	l.songs = newSongs(l.eng.Dir)
	l.songs.players, l.songs.turn, l.songs.opened = was.players, was.turn+1, true
	l.eng.Song = nil
	if err := os.RemoveAll(was.folder); err != nil {
		log.Printf("the old song light shows can't be removed: %v", err)
	}
}

func showFile(id string, version int) string { return fmt.Sprintf("song-%s.%d.json", id, version) }

// ---- getting them

// fetchSongs reads what's here, then keeps it up to date: the list when it changed, then one show after another.
func (l *Link) fetchSongs(t float64) {
	s := &l.songs
	if s.busy || t < s.next {
		return
	}
	folder, token := s.folder, l.token()
	work := func(f func() (func(), error)) {
		s.busy = true
		turn := s.turn
		l.do(func() func() {
			done, err := f()
			return func() {
				if s := &l.songs; turn == s.turn {
					s.busy = false
					if err != nil {
						s.next = l.eng.Mono() + retryAfter
						l.said.Say("song light shows", "can't be fetched: "+err.Error())
						return
					}
					l.said.Say("song light shows", "")
					done()
				}
			}
		})
	}
	switch {
	case !s.opened:
		work(func() (func(), error) {
			a := new(songsAnswer)
			data, err := os.ReadFile(filepath.Join(folder, songList))
			if err == nil {
				err = json.Unmarshal(data, a)
			}
			if err != nil {
				return func() { s.opened = true }, nil // nothing yet, or damaged: it's fetched again
			}
			missing := missingShows(folder, a, false)
			return func() { s.opened = true; l.songs.take(a, missing) }, nil
		})
	case s.want >= 0 && s.want != s.have:
		want := s.want
		work(func() (func(), error) {
			a := new(songsAnswer)
			data, err := l.server.songs(token)
			if err == nil {
				err = json.Unmarshal(data, a)
			}
			if err != nil {
				return nil, err
			}
			a.Version = want
			missing := missingShows(folder, a, true)
			if data, err = json.Marshal(a); err == nil {
				err = config.WriteFile(filepath.Join(folder, songList), data)
			}
			if err != nil {
				log.Printf("the list of song light shows can't be saved: %v", err) // it still works until a restart
			}
			return func() { l.songs.take(a, missing); l.dirty = true }, nil
		})
	case len(s.missing) > 0:
		id := s.missing[0]
		if slices.Contains(s.missing, s.needed) { // it's playing right now
			id = s.needed
		}
		work(func() (func(), error) {
			data, err := l.server.song(token, id)
			var no refused
			gone := errors.As(err, &no) && no.code == 404
			if err != nil && !gone {
				return nil, err
			}
			version := 0
			if !gone {
				show, err := song.Parse(data)
				if err == nil && show.SongID != id {
					err = errors.New("it's another song's")
				}
				if err != nil {
					log.Printf("the light show for song %s can't be used: %v", id, err)
				} else if err = config.WriteFile(filepath.Join(folder, showFile(id, show.Version)), data); err != nil {
					return nil, err
				} else {
					version = show.Version
				}
			}
			return func() {
				s := &l.songs
				s.missing = slices.DeleteFunc(s.missing, func(m string) bool { return m == id })
				if _, listed := s.list[id]; listed {
					s.list[id] = version // can be newer than the list said. 0 = there's none to play
				}
				l.dirty = l.dirty || len(s.missing) == 0
			}, nil
		})
	}
}

// missingShows compares the list with the folder; tidy also removes what isn't listed any more.
func missingShows(folder string, a *songsAnswer, tidy bool) []string {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		log.Printf("no folder for song light shows: %v", err)
	}
	files, _ := os.ReadDir(folder)
	here := map[string]bool{}
	for _, f := range files {
		here[f.Name()] = true
	}
	missing := []string{}
	listed := map[string]bool{songList: true}
	for _, s := range a.Songs {
		if !song.UsableID(s.SongID) {
			continue
		}
		name := showFile(s.SongID, s.Version)
		listed[name] = true
		if !here[name] {
			missing = append(missing, s.SongID)
		}
	}
	if tidy {
		for name := range here {
			if !listed[name] && strings.HasPrefix(name, "song-") {
				os.Remove(filepath.Join(folder, name))
			}
		}
	}
	return missing
}

func (s *songs) take(a *songsAnswer, missing []string) {
	s.have, s.missing, s.list, s.sticks = a.Version, missing, map[string]int{}, map[beat.Stick]stickTracks{}
	for _, it := range a.Songs {
		s.list[it.SongID] = it.Version
	}
	for _, in := range a.Sticks { // the newest first
		id := beat.Stick{Name: in.Name, CreatedAt: in.CreatedAt}
		if _, twice := s.sticks[id]; twice {
			continue
		}
		t := stickTracks{map[uint32]stickTrack{}, map[uint32]stickTrack{}}
		for _, k := range in.Tracks {
			t.classic[k.TrackID] = stickTrack{k.SongID, k.Offset}
			if k.PlusID != nil {
				t.plus[*k.PlusID] = stickTrack{k.SongID, k.Offset}
			}
		}
		s.sticks[id] = t
	}
	for id := range s.ready {
		if _, listed := s.list[id]; !listed { // deleted, or switched off
			s.drop(id)
		}
	}
}

func (s *songs) drop(id string) {
	delete(s.ready, id)
	s.order = slices.DeleteFunc(s.order, func(o string) bool { return o == id })
}

// show is a song's show, nil while it isn't here. One that changed keeps playing as it was until the new one is.
func (l *Link) show(id string) *song.Show {
	s := &l.songs
	version, listed := s.list[id]
	if !listed || version == 0 {
		return nil
	}
	s.needed = id
	got := s.ready[id]
	if got != nil {
		if len(s.order) > 0 && s.order[len(s.order)-1] != id {
			s.order = append(slices.DeleteFunc(s.order, func(o string) bool { return o == id }), id)
		}
		if got.Version == version {
			return got
		}
	}
	if s.reading[id] || slices.Contains(s.missing, id) {
		return got
	}
	s.reading[id] = true
	turn, path := s.turn, filepath.Join(s.folder, showFile(id, version))
	l.do(func() func() {
		var show *song.Show
		data, err := os.ReadFile(path)
		if err == nil {
			show, err = song.Parse(data)
		}
		if err == nil && (show.SongID != id || show.Version != version) {
			err = errors.New("it's another one's")
		}
		if err != nil {
			os.Remove(path)
		}
		return func() {
			s := &l.songs
			if turn != s.turn {
				return
			}
			delete(s.reading, id)
			if now, listed := s.list[id]; !listed || now != version {
				return
			}
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					log.Printf("the light show for song %s is damaged, so it's fetched again: %v", id, err)
				}
				s.missing = append(s.missing, id)
				return
			}
			s.drop(id)
			s.ready[id] = show
			s.order = append(s.order, id)
			for len(s.order) > songsReady {
				s.drop(s.order[0])
			}
		}
	})
	return got
}

// ---- playing them

// followSongs puts the show of what's playing on the lights: one started by hand, else the DJ's. Without one, or outside
// it, the scene has the lights.
func (l *Link) followSongs() {
	s := &l.songs
	remote := l.Status == Paired && l.Mode == Remote
	if s.players != nil {
		s.players.Follow(remote && s.on)
	}
	was := s.now
	s.now = songStatus{Missing: len(s.missing), Players: []beat.Player{}}
	if s.players != nil && s.on {
		s.now.Players = s.players.Players()
	}
	l.eng.Song = nil
	if remote {
		nudge := float64(l.eng.Cfg.BeatNudgeMS) / 1000
		if !l.playByHand(nudge) && s.on && s.players != nil {
			l.playDJ(nudge)
		}
	}
	if s.now.SongID != was.SongID || s.now.Problem != was.Problem {
		l.dirty = true
	}
}

func (l *Link) put(show *song.Show, at float64) bool {
	if !(at >= 0 && at < float64(show.Grid.Beats)) {
		return false
	}
	l.eng.Song = &engine.Song{Show: show, Beat: at, StayOut: l.songs.stayOut}
	l.songs.now.SongID = show.SongID
	return true
}

func (l *Link) playByHand(nudge float64) bool {
	s := &l.songs
	p := s.play
	if p == nil {
		return false
	}
	show := l.show(p.SongID)
	if show == nil {
		if _, listed := s.list[p.SongID]; !listed && s.have >= 0 {
			s.now.Problem = "The song that was started has no light show on this PC"
		}
		return false
	}
	g := &show.Grid
	speed := 1.0
	if p.BPM > 0 {
		speed = clamp(p.BPM, minTempo, maxTempo) / g.BPM(p.Beat)
	}
	at := g.Beat(g.MS(p.Beat) + (l.eng.Tracker.Clock()-nudge-p.at)*1000*speed)
	if at >= float64(g.Beats) {
		s.playDone, s.play = p.ID, nil
		return false
	}
	s.now.ByHand = l.put(show, at)
	return s.now.ByHand
}

func (l *Link) playDJ(nudge float64) {
	s := &l.songs
	s.now.Problem = cut(s.players.Problem(), 200)
	p, ok := s.players.Lead(nudge)
	if !ok {
		return
	}
	s.now.Deck = p.Deck
	stick, ok := s.players.Stick(p.From)
	if !ok {
		return
	}
	tracks := s.sticks[stick]
	ids := tracks.classic
	if p.Plus {
		ids = tracks.plus
	}
	k, ok := ids[p.Track]
	if !ok {
		return
	}
	show := l.show(k.song)
	if show == nil {
		return
	}
	at := p.Beat + k.offset
	// a track whose tempo is nothing like the show's is another track
	if own := show.Grid.BPM(at); math.Abs(p.BPM-own) > own*sameTempo {
		s.now.Problem = fmt.Sprintf("Player %d plays at %.1f BPM, but that track's light show was made for %.1f, so it isn't used", p.Deck, p.BPM, own)
		return
	}
	l.put(show, at)
}
