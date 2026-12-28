// Package song is a song's light show: looks for each area on the song's own beats, plus short hits on top. XI Library
// writes them, XI Booking keeps them (its src/lib/lighting-songs.ts has the same rules and the editor's preview), and this
// app plays them by where the player is in the song. What shows at a beat is worked out from the beat alone, so a loop,
// a jump or a player that goes backwards all come out right.
//
// Beats count from 0, the first line of the song's beat grid. CDJs count from 1.
package song

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

const (
	touching = 0.001 // beats: blocks this close follow each other without a gap
	pulse    = 0.7   // the same shape as Beat sync's
	white    = "#ffffff"
)

var id = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// UsableID says whether a song id is safe as a file's name.
func UsableID(s string) bool { return id.MatchString(s) }

type (
	// Show is one version of one song.
	Show struct {
		SongID  string `json:"songId"`
		Version int    `json:"version"`
		Title   string `json:"title"`
		Artist  string `json:"artist"`
		Grid    Grid   `json:"grid"`
		Lanes   []Lane `json:"lanes"`
		Hits    []Hit  `json:"hits"`
	}
	Grid struct {
		FirstBeatMS float64 `json:"firstBeatMs"`
		Downbeat    int     `json:"downbeat"` // which of the first four beats is a bar's first
		Beats       int     `json:"beats"`    // how many the song has
		Tempo       []Tempo `json:"tempo"`
	}
	Tempo struct {
		Beat float64 `json:"beat"`
		BPM  float64 `json:"bpm"`
	}
	// Lane is everything one area does.
	Lane struct {
		Area   string  `json:"area"`
		Blocks []Block `json:"blocks"`
	}
	Block struct {
		Beat    float64     `json:"beat"`
		Beats   float64     `json:"beats"`
		Look    config.Look `json:"-"` // at full brightness: Level has the block's own
		Level   float64     `json:"-"`
		FadeIn  float64     `json:"fadeIn"`  // beats of crossfade from what came before
		LevelTo *float64    `json:"levelTo"` // brightness slides to this by the end
		Pulse   *Pulse      `json:"pulse"`
	}
	// Pulse is brightness jumping to High on every beat (or bar) and falling to Low, in percent.
	Pulse struct {
		Low  float64 `json:"low"`
		High float64 `json:"high"`
		Bar  bool    `json:"bar"`
	}
	// Hit is a short effect on top of the lanes.
	Hit struct {
		Beat  float64  `json:"beat"`
		Beats float64  `json:"beats"`
		Kind  string   `json:"kind"` // white, colour, blackout or strobe
		Color string   `json:"color"`
		Level float64  `json:"level"`
		Every float64  `json:"every"` // strobe: beats from one flash to the next
		Areas []string `json:"areas"` // empty = every lane
	}
)

// UnmarshalJSON makes the look safe, as everywhere looks come in.
func (b *Block) UnmarshalJSON(data []byte) error {
	type plain Block
	in := struct {
		*plain
		Look map[string]any `json:"look"`
	}{plain: (*plain)(b)}
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	b.Look = config.ParseLook(in.Look)
	b.Look.Steps, b.Look.Cycle = nil, 0
	if b.Look.Mode != "solid" && b.Look.Mode != "pattern" {
		b.Look.Mode = "off"
	}
	b.Level, b.Look.Level = b.Look.Level, 1
	return nil
}

// Parse reads a show as XI Booking sends it. XI Booking has checked it; this refuses only what couldn't be played.
func Parse(data []byte) (*Show, error) {
	s := new(Show)
	if err := json.Unmarshal(data, s); err != nil {
		return nil, err
	}
	g := &s.Grid
	switch {
	case !UsableID(s.SongID):
		return nil, errors.New("no song id")
	case g.Beats < 1 || len(g.Tempo) == 0:
		return nil, errors.New("no beat grid")
	case slices.ContainsFunc(g.Tempo, func(t Tempo) bool { return !(t.BPM > 0) }):
		return nil, errors.New("a tempo of 0")
	}
	byBeat := func(a, b float64) int { return int(math.Copysign(1, a-b)) }
	slices.SortStableFunc(g.Tempo, func(a, b Tempo) int { return byBeat(a.Beat, b.Beat) })
	g.Tempo[0].Beat = 0
	for i := range s.Lanes {
		l := &s.Lanes[i]
		l.Blocks = slices.DeleteFunc(l.Blocks, func(b Block) bool { return !(b.Beats > 0) })
		slices.SortStableFunc(l.Blocks, func(a, b Block) int { return byBeat(a.Beat, b.Beat) })
	}
	s.Hits = slices.DeleteFunc(s.Hits, func(h Hit) bool { return !(h.Beats > 0) || h.Kind == "strobe" && !(h.Every > 0) })
	slices.SortStableFunc(s.Hits, func(a, b Hit) int { return byBeat(a.Beat, b.Beat) })
	return s, nil
}

// ---- beats and time

// MS is when a beat falls, in milliseconds into the song at its own speed.
func (g *Grid) MS(beat float64) float64 {
	ms := g.FirstBeatMS
	for i, t := range g.Tempo {
		if i+1 == len(g.Tempo) || beat <= g.Tempo[i+1].Beat {
			return ms + (beat-t.Beat)*60_000/t.BPM // before the first beat the first tempo runs backwards
		}
		ms += (g.Tempo[i+1].Beat - t.Beat) * 60_000 / t.BPM
	}
	return ms
}

// Beat is the other way round.
func (g *Grid) Beat(ms float64) float64 {
	from := g.FirstBeatMS
	for i, t := range g.Tempo {
		if i+1 < len(g.Tempo) {
			if next := from + (g.Tempo[i+1].Beat-t.Beat)*60_000/t.BPM; ms > next {
				from = next
				continue
			}
		}
		return t.Beat + (ms-from)*t.BPM/60_000
	}
	return 0
}

// BPM is the song's own tempo at a beat.
func (g *Grid) BPM(beat float64) float64 {
	bpm := g.Tempo[0].BPM
	for _, t := range g.Tempo {
		if t.Beat <= beat {
			bpm = t.BPM
		}
	}
	return bpm
}

// ---- what plays at a beat

// Lane is what an area does, nil when the show leaves it alone.
func (s *Show) Lane(area string) *Lane {
	for i := range s.Lanes {
		if s.Lanes[i].Area == area {
			return &s.Lanes[i]
		}
	}
	return nil
}

// At is the block on at a beat (-1 = a gap, which is dark), the one it's fading in from (-1 = from dark) and how far
// that has got: 1 is all the way in.
func (l *Lane) At(beat float64) (now, from int, mix float64) {
	now = slices.IndexFunc(l.Blocks, func(b Block) bool { return beat >= b.Beat && beat < b.Beat+b.Beats })
	if now < 0 {
		return -1, -1, 1
	}
	b := &l.Blocks[now]
	if !(b.FadeIn > 0) || beat >= b.Beat+b.FadeIn {
		return now, -1, 1
	}
	if from = now - 1; from >= 0 && l.Blocks[from].end() < b.Beat-touching {
		from = -1
	}
	return now, from, (beat - b.Beat) / b.FadeIn
}

func (b *Block) end() float64 { return b.Beat + b.Beats }

// Seconds is the clock the block's look runs on, from its start: half a second a beat, so 120 BPM is normal speed.
func (b *Block) Seconds(beat float64) float64 { return (beat - b.Beat) * 0.5 }

// Brightness is the block's level or its slide, times its pulse.
func (b *Block) Brightness(beat float64, g *Grid) float64 {
	beat = min(beat, b.end()) // while the next one fades in over it
	level := b.Level
	if b.LevelTo != nil {
		level += (*b.LevelTo - level) * clamp01((beat-b.Beat)/b.Beats)
	}
	if b.Pulse == nil {
		return level
	}
	every := 1.0
	if b.Pulse.Bar {
		every = 4
	}
	at := (beat - float64(g.Downbeat)) / every
	p := min(1, (at-math.Floor(at))/pulse)
	low, high := b.Pulse.Low/100, b.Pulse.High/100
	return level * (high - (high-low)*(1-(1-p)*(1-p)))
}

// HitAt is the hit on an area at a beat: the one that started last, nil when there is none.
func (s *Show) HitAt(area string, beat float64) *Hit {
	for i := len(s.Hits) - 1; i >= 0; i-- {
		h := &s.Hits[i]
		if beat >= h.Beat && beat < h.Beat+h.Beats && (len(h.Areas) == 0 || slices.Contains(h.Areas, area)) {
			return h
		}
	}
	return nil
}

// Light is how much a hit adds, 0 to 1. A blackout takes everything away instead.
func (h *Hit) Light(beat float64) (light float64, blackout bool) {
	into := beat - h.Beat
	switch h.Kind {
	case "blackout":
		return 0, true
	case "strobe":
		if math.Mod(into, h.Every) < h.Every/2 {
			return h.Level, false
		}
		return 0, false
	}
	left := 1 - into/h.Beats
	return h.Level * left * left, false
}

// Colour is a hit's, as #rrggbb.
func (h *Hit) Colour() string {
	if h.Kind == "white" {
		return white
	}
	return h.Color
}

func clamp01(x float64) float64 { return min(max(x, 0), 1) }
