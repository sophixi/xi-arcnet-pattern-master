package config

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/patterns"
)

const (
	maxPixelRows   = 48
	maxPixelCols   = 1200
	maxExtraColors = 4
	minColorEvery  = 0.5 // seconds: faster than this whole areas would flash
	maxSteps       = 24  // looks in one zone's timeline
	MaxLoops       = 64  // loops one of them can stay
	maxPicks       = 16
	maxLights      = 128 // lights in a zone that can be set one by one
)

// Look is what a zone shows. The names are the ones XI Booking sends (its src/lib/lighting.ts normalizeLook).
type Look struct {
	Mode       string   `json:"mode"` // follow (the main picture), solid, pattern, media, draw or off
	Color      string   `json:"color"`
	Color2     string   `json:"color2"`     // where a pattern is dark
	Colors     []string `json:"colors"`     // more colours for a pattern
	Amounts    []int    `json:"amounts"`    // 1-5: how much each colour gets
	ColorBy    string   `json:"colorBy"`    // where each colour shows
	Low        float64  `json:"low"`        // a pattern's darkest, 0-1: above 0 it never goes dark
	High       float64  `json:"high"`       // and its brightest
	ColorEvery float64  `json:"colorEvery"` // seconds between colour changes, 0 = still
	ColorBlend string   `json:"colorBlend"` // soft or hard
	Level      float64  `json:"level"`      // brightness 0-1
	Pattern    string   `json:"pattern"`
	Speed      float64  `json:"speed"`
	Scale      float64  `json:"scale"`
	Turn       int      `json:"turn"` // degrees clockwise
	Mirror     string   `json:"mirror"`
	Reverse    bool     `json:"reverse"`
	Offset     float64  `json:"offset"` // how far apart rows run, 0 = together
	Media      string   `json:"media"`  // a file in the media folder
	Pixels     string   `json:"pixels"` // draw: rows of digits 0-9 joined by "/"
	Text       string   `json:"text"`   // the words the drawing was made from
	Aim        string   `json:"aim"`    // moving heads: a spot, or 2-4 joined by "|"
	Sweep      int      `json:"sweep"`  // 0 stay on the first spot, 1 slow, 2 very slow, 3 each head its own spot
	Haze       int      `json:"haze"`   // 0-3
	Switch     string   `json:"switch"` // relays: on, off or keep

	// Left out when unused.
	Wide        bool               `json:"wide,omitempty"`        // a pattern drawn across the whole venue
	Beam        map[string]float64 `json:"beam,omitempty"`        // strobe, gobo, focus...: see beam.go
	Motion      *Motion            `json:"motion,omitempty"`      // heads moving around where they point
	Pos         map[int][2]float64 `json:"pos,omitempty"`         // heads pointed by hand: pan and tilt, 0-1
	SpotOf      map[int]string     `json:"spotOf,omitempty"`      // heads on a spot of their own
	MoveTime    float64            `json:"moveTime,omitempty"`    // seconds heads take to a new place; 0 = at once
	Picks       []Pick             `json:"picks,omitempty"`       // single lights showing something else
	LightLevels map[int]float64    `json:"lightLevels,omitempty"` // single lights' own brightness
	Steps       []Step             `json:"steps,omitempty"`       // a timeline; the look itself is then its first step
	Cycle       int                `json:"cycle,omitempty"`       // the whole scene's length in loops
}

// Pick is some lights of a zone and what they show.
type Pick struct {
	Lights []int `json:"lights"`
	Look   Look  `json:"look"`
}

// Step is a look and how many loops it stays.
type Step struct {
	Look  Look `json:"look"`
	Loops int  `json:"loops"`
}

// ParseLook makes any input a valid look.
func ParseLook(v any) Look {
	f := asFields(v)
	out := pickedLook(f)
	var steps []Step
	raw := asList(f["steps"])
	for _, s := range raw[:min(len(raw), maxSteps)] {
		if st := asFields(s); st != nil {
			steps = append(steps, Step{pickedLook(asFields(st["look"])), wholeUp(st["loops"], 1, 1, MaxLoops)})
		}
	}
	if steps == nil {
		return out
	}
	own := 0
	for _, s := range steps {
		own += s.Loops
	}
	out = steps[0].Look
	out.Steps, out.Cycle = steps, wholeUp(f["cycle"], own, own, maxSteps*MaxLoops)
	return out
}

// pickedLook is a look without a timeline: what one step holds.
func pickedLook(f fields) Look {
	out := plainLook(f)
	taken := map[int]bool{}
	raw := asList(f["picks"])
	for _, p := range raw[:min(len(raw), maxPicks)] {
		pick := asFields(p)
		var lights []int
		for _, l := range asList(pick["lights"]) {
			n, ok := l.(float64)
			if i := int(n); ok && float64(i) == n && i >= 0 && i < maxLights && !taken[i] {
				taken[i] = true
				lights = append(lights, i)
			}
		}
		if lights != nil {
			slices.Sort(lights)
			out.Picks = append(out.Picks, Pick{lights, plainLook(asFields(pick["look"]))})
		}
	}
	readAims(&out, f)
	for k, v := range asFields(f["lightLevels"]) {
		i, err := strconv.Atoi(strings.TrimSpace(k))
		level, ok := number(v)
		if err == nil && ok && i >= 0 && i < maxLights && level < 1 {
			if out.LightLevels == nil {
				out.LightLevels = map[int]float64{}
			}
			out.LightLevels[i] = max(level, 0)
		}
	}
	return out
}

// plainLook is one look, for every light alike.
func plainLook(f fields) Look {
	or := func(key string, def any) any {
		if v, ok := f[key]; ok {
			return v
		}
		return def
	}
	out := Look{
		Mode:       oneOf(f["mode"], "follow", "follow", "solid", "pattern", "media", "draw", "off"),
		Color:      color(or("color", ""), "#ffffff"),
		Color2:     color(or("color2", ""), "#000000"),
		Colors:     []string{},
		ColorBy:    oneOf(f["colorBy"], "brightness", "brightness", "across", "up", "bars", "mixed", "time"),
		ColorBlend: oneOf(f["colorBlend"], "soft", "hard"),
		Pattern:    "Noise",
		High:       1, Level: 1, Speed: 1, Scale: 1, Offset: 1,
		Mirror: oneOf(f["mirror"], "none", "sides", "ends", "both"),
		Switch: oneOf(f["switch"], "keep", "on", "off"),
		Media:  baseName(text(f["media"])),
		Pixels: drawing(f["pixels"]),
	}
	out.Reverse, _ = f["reverse"].(bool)
	if name := text(f["pattern"]); patterns.Find(name) != nil {
		out.Pattern = name
	}
	level, ok1 := number(or("level", 1.0))
	speed, ok2 := number(or("speed", 1.0))
	scale, ok3 := number(or("scale", 1.0))
	if ok1 && ok2 && ok3 {
		out.Level, out.Speed, out.Scale = clamp(level, 0, 1), clamp(speed, 0, 4), clamp(scale, 0.25, 4)
	}
	turn, ok1 := number(or("turn", 0.0))
	offset, ok2 := number(or("offset", 1.0))
	if ok1 && ok2 && math.Abs(turn) < 1e9 {
		out.Turn = ((int(math.Floor(turn+0.5)) % 360) + 360) % 360
		out.Offset = clamp(offset, 0, 2)
	}
	low, ok1 := number(or("low", 0.0))
	high, ok2 := number(or("high", 1.0))
	if ok1 && ok2 {
		out.High = clamp(high, 0, 1)
		out.Low = clamp(low, 0, out.High)
	}
	more := asList(f["colors"])
	for _, c := range more[:min(len(more), maxExtraColors)] {
		out.Colors = append(out.Colors, color(c, "#ffffff"))
	}
	amounts := asList(f["amounts"])
	for i := range 1 + len(out.Colors) {
		n := 1
		if i < len(amounts) {
			if v, ok := number(amounts[i]); ok {
				n = whole(v, 1, 5)
			}
		}
		out.Amounts = append(out.Amounts, n)
	}
	if every, ok := number(f["colorEvery"]); ok && every > 0 {
		out.ColorEvery = clamp(every, minColorEvery, 60)
	} else if out.ColorBy == "time" {
		out.ColorEvery = 4
	}
	out.Text = cut(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, text(f["text"])), 120)
	var aims []string
	for _, a := range strings.Split(text(f["aim"]), "|") {
		if a = strings.TrimSpace(a); a != "" && len(aims) < 4 {
			aims = append(aims, cut(a, 30))
		}
	}
	out.Aim = strings.Join(aims, "|")
	sweep, ok1 := number(or("sweep", 0.0))
	haze, ok2 := number(or("haze", 0.0))
	if ok1 && ok2 {
		out.Sweep, out.Haze = whole(sweep, 0, 2), whole(haze, 0, 3)
		if sweep == SweepSplit { // the Python app holds anything above 2 at 2
			out.Sweep = SweepSplit
		}
	}
	wide, _ := f["wide"].(bool)
	out.Wide = wide && out.Mode == "pattern"
	out.Beam = readBeam(f["beam"])
	out.Motion = readMotion(f["motion"])
	return out
}

func color(v any, def string) string {
	c := strings.ToLower(strings.TrimSpace(text(v)))
	if len(c) == 7 && c[0] == '#' {
		if _, err := strconv.ParseUint(c[1:], 16, 32); err == nil {
			return c
		}
	}
	return def
}

// baseName is the file's name without its folder, whichever way the slashes go.
func baseName(s string) string { return s[strings.LastIndexAny(s, `/\`)+1:] }

// drawing keeps the digits, at most 48 rows of 1200, every row the same length. "" = empty.
func drawing(v any) string {
	s, _ := v.(string)
	rows := strings.Split(s, "/")
	rows = rows[:min(len(rows), maxPixelRows)]
	width := 0
	for i, r := range rows {
		r = strings.Map(func(c rune) rune {
			if c < '0' || c > '9' {
				return -1
			}
			return c
		}, r)
		rows[i] = r[:min(len(r), maxPixelCols)]
		width = max(width, len(rows[i]))
	}
	if width == 0 {
		return ""
	}
	for i, r := range rows {
		rows[i] = r + strings.Repeat("0", width-len(r))
	}
	return strings.Join(rows, "/")
}
