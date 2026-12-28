package engine

import (
	"math"
	"strconv"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/img"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/song"
)

const (
	songSlot = "song"
	songFade = 0.5 // seconds from the scene to a song's show, from one song to the next, and back
)

// Song is the light show of the song that's playing and where it is. It takes over the areas it has a lane for; the
// scene carries on underneath, for the rest and for when the song is over.
type Song struct {
	Show    *song.Show
	Beat    float64
	StayOut map[string]bool // zones that take no part (work lights)
}

// songState is what the engine remembers about it between frames.
type songState struct {
	last  *Song // the frame before
	since float64
}

// lane is what the show does with a zone, nil = nothing.
func (s *Song) lane(z *config.Zone) *song.Lane {
	if s == nil || s.StayOut[z.ID] {
		return nil
	}
	return s.Show.Lane(songArea(z))
}

func songArea(z *config.Zone) string {
	if z.Area == "" {
		return "Other"
	}
	return z.Area
}

// stepSong notices another song starting, or the last one ending, and keeps what the lights show now to fade from.
func (e *Engine) stepSong(dt float64) {
	st := &e.songs
	st.since += dt
	var was, is *song.Show
	if st.last != nil {
		was = st.last.Show
	}
	if e.Song != nil {
		is = e.Song.Show
	}
	if (was == nil) != (is == nil) || was != nil && was.SongID != is.SongID {
		st.since = 0
		for i := range e.Cfg.Zones {
			z := &e.Cfg.Zones[i]
			zs := e.state(z.ID)
			zs.songFrom = nil
			if st.last.lane(z) != nil || e.Song.lane(z) != nil {
				zs.songFrom = zs.grid
			}
			zs.drop(songSlot)
		}
	}
	st.last = e.Song
}

// withSong puts the song's show over what the scene shows, both with their dimmers done.
func (f *frame) withSong(z *config.Zone, st *zoneState, scene *img.Image, level float64) *img.Image {
	out := scene
	if l := f.Song.lane(z); l != nil {
		out = f.songGrid(z, st, l)
		dim(out, level)
	}
	if from := st.songFrom; from != nil {
		k := f.songs.since / songFade
		if k >= 1 || len(from.Pix) != len(out.Pix) {
			st.songFrom = nil
			return out
		}
		mix(out, from, k)
	}
	return out
}

// mix fades a picture in over an older one: k 0 is all the old, 1 all the new. nil = from dark.
func mix(to, from *img.Image, k float64) {
	for i, v := range to.Pix {
		a := 0.0
		if from != nil {
			a = float64(from.Pix[i])
		}
		to.Pix[i] = uint8(a + (float64(v)-a)*k + 0.5)
	}
}

// songGrid is a zone at this beat of the show: the block, its brightness, the crossfade, then any hit. The order is
// XI Booking's src/lib/lighting-song-picture.ts.
func (f *frame) songGrid(z *config.Zone, st *zoneState, l *song.Lane) *img.Image {
	show, beat := f.Song.Show, f.Song.Beat
	block := func(n int) *img.Image {
		if n < 0 {
			return img.New(z.Cols, z.Rows, 3)
		}
		b := &l.Blocks[n]
		at := b.Seconds(beat)
		f.songClock = &at
		// two slots, taken in turns: a block and the one before it can be on together
		g := f.layered(z, st, &b.Look, songSlot+"/"+strconv.Itoa(n%2), 0)
		f.songClock = nil
		dim(g, b.Brightness(beat, &show.Grid))
		return g
	}
	now, from, k := l.At(beat)
	g := block(now)
	if k < 1 {
		mix(g, block(from), k)
	}
	h := show.HitAt(songArea(z), beat)
	if h == nil {
		return g
	}
	light, dark := h.Light(beat)
	if dark {
		clear(g.Pix)
		return g
	}
	c := [3]uint8{255, 255, 255}
	if !z.WhiteOnly() {
		c = rgbOf(h.Colour())
	}
	for i, v := range g.Pix {
		g.Pix[i] = max(v, uint8(math.Round(float64(c[i%3])*light)))
	}
	return g
}
