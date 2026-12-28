package link

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
)

// library is XI Booking's shows; the test changes them.
type library struct {
	silent
	list  map[string]any
	shows map[string]map[string]any
	asked int
}

func (s *library) songs(string) ([]byte, error) { s.asked++; return json.Marshal(s.list) }
func (s *library) song(_, id string) ([]byte, error) {
	s.asked++
	if show := s.shows[id]; show != nil {
		return json.Marshal(show)
	}
	return nil, refused{404}
}

type players struct {
	on    bool
	lead  beat.Playing
	plays bool
}

func (p *players) Follow(on bool)                    { p.on = on }
func (p *players) Problem() string                   { return "" }
func (p *players) Players() []beat.Player            { return nil }
func (p *players) Lead(float64) (beat.Playing, bool) { return p.lead, p.plays }
func (p *players) Stick(s beat.Slot) (beat.Stick, bool) {
	return beat.Stick{Name: "XI", CreatedAt: "2026"}, s.Slot == 3
}

func aShow(id string, version int, color string) map[string]any {
	return map[string]any{"songId": id, "version": version, "title": id, "grid": map[string]any{"firstBeatMs": 100, "downbeat": 0, "beats": 64,
		"tempo": []any{map[string]any{"beat": 0, "bpm": 120}}},
		"lanes": []any{map[string]any{"area": "Stage", "blocks": []any{map[string]any{"beat": 0, "beats": 64, "look": map[string]any{"mode": "solid", "color": color}}}}},
		"hits":  []any{}}
}

func TestSongs(t *testing.T) {
	lib := &library{list: map[string]any{
		"songs": []any{map[string]any{"songId": "a", "version": 1}, map[string]any{"songId": "b", "version": 1}, map[string]any{"songId": "gone", "version": 1}},
		"sticks": []any{map[string]any{"name": "XI", "createdAt": "2026", "tracks": []any{
			map[string]any{"trackId": 7, "plusId": 70, "songId": "a", "beatOffset": 4}, map[string]any{"trackId": 8, "songId": "b"}}}}},
		shows: map[string]map[string]any{"a": aShow("a", 1, "#ff0000"), "b": aShow("b", 1, "#00ff00")}}
	r := &rig{dir: t.TempDir(), t: 1e6}
	dj := &players{}
	settings := map[string]any{"config_version": 2, "booking_token": "tok", "zones": []any{
		map[string]any{"id": "z", "name": "Z", "area": "Stage", "ip": "2.0.0.200", "rows": 1, "cols": 1, "layout": "RGB", "look": map[string]any{"mode": "solid", "color": "#0000ff"}},
		map[string]any{"id": "work", "name": "W", "area": "Stage", "ip": "2.0.0.200", "universe": 1, "rows": 1, "cols": 1, "layout": "RGB", "look": map[string]any{"mode": "solid", "color": "#0000ff"}}}}
	begin := func() {
		r.begin(t, settings)
		r.server = lib
		r.Hear(dj)
		r.Status = Paired
	}
	begin()
	run := func(seconds float64) {
		for end := r.t + seconds; r.t < end; {
			r.step(0.02)
			r.Tick()
			r.eng.Tick(0.02)
			if r.songs.busy || len(r.songs.reading) > 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}
	version := 0
	say := func(in SongsIn) {
		version++
		if in.Play != nil {
			in.Play.at = r.t - in.Play.SinceMS/1000
		}
		r.synced(&State{Changed: true, Version: fmt.Sprint(version), Songs: &in, PollSeconds: 1e6}, nil)
	}
	expect := func(what string, want [3]byte) {
		t.Helper()
		run(1)
		if d := r.out["2.0.0.200 0:0:0"]; len(d) < 3 || [3]byte(d[:3]) != want {
			t.Fatalf("%s: %v (%+v)", what, d, r.songs.now)
		}
		if d := r.out["2.0.0.200 0:0:1"]; [3]byte(d[:3]) != [3]byte{0, 0, 255} {
			t.Fatalf("%s: the work light joined in: %v", what, d)
		}
	}
	scene, red, green := [3]byte{0, 0, 255}, [3]byte{255, 0, 0}, [3]byte{0, 255, 0}
	stay := []string{"work"}
	say(SongsIn{Version: 5, StayOut: stay})
	run(3)
	if r.songs.have != 5 || len(r.songs.missing) != 0 || dj.on {
		t.Fatalf("%+v", r.songs)
	}
	asked := lib.asked

	dj.plays, dj.lead = true, beat.Playing{Deck: 2, From: beat.Slot{Player: 1, Slot: 3}, Track: 7, Beat: 10, BPM: 120}
	expect("songs are off", scene)
	say(SongsIn{On: true, Version: 5, StayOut: stay})
	expect("a song with a show", red)
	if !dj.on || math.Abs(r.eng.Song.Beat-14) > 1e-9 || r.status().Songs.SongID != "a" || r.Busy() == "" {
		t.Fatal(r.eng.Song.Beat, r.songs.now)
	}
	dj.lead.Track = 8
	expect("the next song", green)
	dj.lead.Track = 9
	expect("a song without one", scene)
	dj.lead.Track = 70
	expect("an id from the other library", scene)
	dj.lead.Plus = true
	expect("a CDJ-3000X's id", red)
	dj.lead.Track = 7
	expect("a CDJ-3000X with the older id", scene)
	dj.lead.Track = 70
	dj.lead.BPM = 100
	expect("another track with that id", scene)
	if r.songs.now.Problem == "" {
		t.Fatal("no word about the tempo")
	}
	dj.lead.Track, dj.lead.Plus = 7, false
	dj.lead.BPM, dj.lead.Beat = 121, 61
	expect("after the show's end", scene)
	dj.lead.Beat, dj.lead.From.Slot = 1, 2
	expect("a stick nobody knows", scene)
	dj.lead.From.Slot = 3
	r.Mode = Local
	expect("someone took over on this PC", scene)
	r.Mode = Remote
	expect("and gave back", red)

	// by hand: at 60 beats a minute the song runs at half its speed
	say(SongsIn{Version: 5, StayOut: stay, Play: &PlayIn{ID: "1", SongID: "b", Beat: 8, SinceMS: 2000, BPM: 60}})
	run(0.02)
	at := r.eng.Song.Beat
	if math.Abs(at-10.02) > 0.05 {
		t.Fatal("started at", at)
	}
	expect("by hand", green)
	say(SongsIn{Version: 5, StayOut: stay, Play: &PlayIn{ID: "1", SongID: "b", Beat: 8, SinceMS: 9000, BPM: 60}}) // the same start
	run(1)
	if d := r.eng.Song.Beat - at; math.Abs(d-2) > 0.05 {
		t.Fatal("moved", d, "beats in 2 seconds")
	}
	run(60)
	expect("the song is over", scene)
	if r.songs.play != nil {
		t.Fatal("still playing")
	}

	// a restart without internet: everything is here
	if lib.asked != asked {
		t.Error("asked again for what it had")
	}
	begin()
	r.server = silent{}
	say(SongsIn{On: true, Version: 5, StayOut: stay})
	dj.lead.Track = 7
	expect("from the disk", red)

	// a changed show replaces the old one, a damaged file is fetched again, one that's gone is removed
	r.server = lib
	lib.shows["a"] = aShow("a", 2, "#ffffff")
	lib.list["songs"] = []any{map[string]any{"songId": "a", "version": 2}}
	say(SongsIn{On: true, Version: 6, StayOut: stay})
	run(16)
	expect("the new version", [3]byte{255, 255, 255})
	if files, _ := os.ReadDir(filepath.Join(r.dir, songFolder)); len(files) != 2 {
		t.Fatal(files)
	}
	os.WriteFile(filepath.Join(r.dir, songFolder, showFile("a", 2)), []byte("{"), 0o644)
	r.songs.drop("a")
	run(1)
	expect("a damaged file", [3]byte{255, 255, 255})

	r.forgetSongs()
	if _, err := os.Stat(filepath.Join(r.dir, songFolder)); err == nil {
		t.Fatal("another venue's shows are still here")
	}
	expect("nothing left", scene)
}
