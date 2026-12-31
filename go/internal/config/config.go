package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
)

const (
	MaxSections = 128 // sections of one light
	maxMapCells = 64
	maxMapBars  = 4096 // on a venue-wide layout every light in the building counts as one
	maxFade     = 10.0
)

var rates = []int{12, 24, 30, 40, 60, 120} // frames a second

// Channel is one DMX channel of a light set up in XI Booking: its job, the value it's held at (for jobs that hold one)
// and which section of the light it drives, from 1 (0 = the whole light).
type Channel struct {
	Job     string  `json:"job"`
	Value   int     `json:"value"`
	Pixel   int     `json:"pixel"`
	Degrees float64 `json:"degrees,omitempty"` // how far pan or tilt goes in all; 0 = not known
	Beam    *Beam   `json:"beam,omitempty"`    // what a look can do with it, instead of only holding the value
	Lamp    *Lamp   `json:"lamp,omitempty"`    // it turns the lamp off and on
}

// Lamp is the values of a channel that turn a light's lamp off and on. Held at its own value otherwise.
type Lamp struct {
	Off int `json:"off"`
	On  int `json:"on"`
}

var jobs = []string{"red", "green", "blue", "white", "amber", "uv", "lime", "dimmer", "shutter", "pan", "panFine",
	"tilt", "tiltFine", "speed", "haze", "fan", "relay", "fixed"}

var jobLetter = map[string]byte{"red": 'R', "green": 'G', "blue": 'B', "white": 'W', "amber": 'A', "dimmer": 'L', "uv": 'L'}

// Map is where a zone's lights hang (XI Booking's Lights -> Layout). Patterns are drawn on Rows x Cols cells, and XY is
// each pixel's place on them, 0-1 across and down. Bars, Len and At are the bars as lines of lights: how many, how long,
// and each pixel's bar and place along it. Gap is the widest empty stretch between lights, in cells.
type Map struct {
	Rows int          `json:"rows"`
	Cols int          `json:"cols"`
	XY   [][2]float64 `json:"xy"`
	Bars int          `json:"bars,omitempty"`
	Len  int          `json:"len,omitempty"`
	At   [][2]int     `json:"at,omitempty"`
	Gap  [2]float64   `json:"gap"`
}

// Zone is one group of lights and where they are on the network.
type Zone struct {
	Name           string                  `json:"name"`
	Enabled        bool                    `json:"enabled"`
	IP             string                  `json:"ip"`
	Net            int                     `json:"net"`
	Subnet         int                     `json:"subnet"`
	Universe       int                     `json:"universe"`
	StartChannel   int                     `json:"start_channel"`
	Cols           int                     `json:"cols"`
	Rows           int                     `json:"rows"`
	Layout         string                  `json:"layout"` // a letter for each channel of a pixel: LRGBWADO0
	RowPerUniverse bool                    `json:"row_per_universe"`
	Serpentine     bool                    `json:"serpentine"`
	FlipX          bool                    `json:"flip_x"`
	FlipY          bool                    `json:"flip_y"`
	Brightness     float64                 `json:"brightness"`
	Region         [4]float64              `json:"region"` // x, y, w, h on the main picture, 0-1
	ID             string                  `json:"id"`
	Area           string                  `json:"area"`
	Look           Look                    `json:"look"`
	Channels       []Channel               `json:"channels"`
	Map            *Map                    `json:"map"`
	Spots          map[string][][2]float64 `json:"spots"`             // moving heads: spot -> pan and tilt of each light, 0-1
	Dead           [][][][2]float64        `json:"dead,omitempty"`    // moving heads: light -> dead zone -> its corners as pan and tilt; none = the head isn't marked there
	ByHand         bool                    `json:"by_hand,omitempty"` // dark until a person starts it (engine/byhand.go)
	Source         string                  `json:"source"`            // "booking": XI Booking made it and keeps it
}

// Scene is looks for some zones. Beat is its own Beat sync, nil = leave it as it is.
type Scene struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Fade     float64         `json:"fade"`
	Looks    map[string]Look `json:"looks"`
	RenterOK bool            `json:"renter_ok"`
	Beat     *beat.Settings  `json:"beat"`
}

// Config is the whole settings file.
type Config struct {
	BindIP           string             `json:"bind_ip"`
	Version          int                `json:"config_version"`
	FPS              int                `json:"fps"`
	ArtSync          bool               `json:"art_sync,omitempty"` // boxes put out each frame together (engine.ArtNet.Sync)
	Brightness       float64            `json:"brightness"`         // 0 black, 0.5 unchanged, 1 white
	Contrast         float64            `json:"contrast"`
	Hue              float64            `json:"hue"`
	Tint             float64            `json:"tint"`
	Gamma            float64            `json:"gamma"`
	PanSpeed         float64            `json:"pan_speed"`
	PanDir           string             `json:"pan_dir"`
	Fit              string             `json:"fit"`
	PatternSpeed     float64            `json:"pattern_speed"`
	PatternScale     float64            `json:"pattern_scale"`
	Grayscale        bool               `json:"grayscale"`
	CanvasW          int                `json:"canvas_w"`
	CanvasH          int                `json:"canvas_h"`
	MediaFolder      string             `json:"media_folder"`
	LastPlayed       string             `json:"last_played"`
	AutoUpdate       bool               `json:"auto_update"`
	UpdateHour       int                `json:"update_hour"`
	LastUpdateCheck  string             `json:"last_update_check"`
	UpdateCheckDone  string             `json:"update_check_done"`
	MasterLevel      float64            `json:"master_level"`
	AreaLevels       map[string]float64 `json:"area_levels"`
	Scenes           []Scene            `json:"scenes"`
	CurrentScene     string             `json:"current_scene"`
	StartWithWindows bool               `json:"start_with_windows"`
	BookingURL       string             `json:"booking_url"`
	BookingToken     string             `json:"booking_token"`
	LinkCache        any                `json:"link_cache"` // the last state XI Booking sent (internal/link)
	LinkClaim        int                `json:"link_claim"`
	SetupDone        []string           `json:"setup_done"`
	ScenesSent       bool               `json:"scenes_sent"`
	BeatMotion       bool               `json:"beat_motion"`
	BeatNudgeMS      int                `json:"beat_nudge_ms"`
	LocalIP          string             `json:"local_ip"`
	Zones            []Zone             `json:"zones"`
}

// NewID is a fresh id for a zone or scene.
func NewID() string {
	var b [6]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Parse checks a settings file already read from JSON; anything missing gets its default.
func Parse(v any) (*Config, error) {
	in := asFields(v)
	n := &need{in: in}
	c := &Config{
		BindIP:           n.text("bind_ip", ""),
		Version:          2,
		FPS:              nearestRate(n.number("fps", 60, 1, 120)),
		ArtSync:          n.flag("art_sync", false),
		Brightness:       n.number("brightness", 0.5, 0, 1),
		Contrast:         n.number("contrast", 1, 0, 3),
		Hue:              n.number("hue", 30, -1e6, 1e6),
		Tint:             n.number("tint", 0, 0, 1),
		Gamma:            n.number("gamma", 2.2, 0.2, 4),
		PanSpeed:         n.number("pan_speed", 0.15, 0, 5),
		PanDir:           oneOf(in["pan_dir"], "left", "left", "right", "up", "down"),
		Fit:              oneOf(in["fit"], "crop", "crop", "stretch"),
		PatternSpeed:     n.number("pattern_speed", 1, 0, 4),
		PatternScale:     n.number("pattern_scale", 1, 0.25, 4),
		Grayscale:        n.flag("grayscale", true),
		CanvasW:          n.whole("canvas_w", 350, 16, 4096),
		CanvasH:          n.whole("canvas_h", 120, 16, 4096),
		MediaFolder:      n.text("media_folder", "media"),
		LastPlayed:       n.text("last_played", ""),
		AutoUpdate:       n.flag("auto_update", true),
		UpdateHour:       n.whole("update_hour", 8, 0, 23),
		LastUpdateCheck:  n.text("last_update_check", ""),
		UpdateCheckDone:  cut(n.text("update_check_done", ""), 60),
		MasterLevel:      n.number("master_level", 1, 0, 1),
		AreaLevels:       map[string]float64{},
		Scenes:           []Scene{},
		CurrentScene:     n.text("current_scene", ""),
		StartWithWindows: n.flag("start_with_windows", true),
		BookingURL:       strings.TrimRight(strings.TrimSpace(n.text("booking_url", "https://app.factoryxi.club")), "/"),
		BookingToken:     strings.TrimSpace(n.text("booking_token", "")),
		LinkCache:        map[string]any{},
		SetupDone:        []string{},
		ScenesSent:       n.flag("scenes_sent", false),
		BeatMotion:       in["beat_motion"] != false,
	}
	c.Hue = math.Mod(math.Mod(c.Hue, 360)+360, 360)
	if in["link_claim"] != nil {
		c.LinkClaim = n.whole("link_claim", 0, 0, math.MaxInt32)
	}
	if v, ok := number(or(in, "config_version", 1.0)); in != nil && (!ok || v < 2) { // brightness used to be a dimmer
		c.Brightness, c.FPS = 0.5, 60
	}
	if cache := asFields(in["link_cache"]); cache != nil {
		c.LinkCache = map[string]any(cache)
	}
	for k, v := range asFields(in["area_levels"]) {
		level, ok := number(v)
		if !ok {
			return nil, fmt.Errorf("the dimmer of area %q isn't a number", k)
		}
		c.AreaLevels[k] = clamp(level, 0, 1)
	}
	for _, s := range asList(in["scenes"]) {
		c.Scenes = append(c.Scenes, ParseScene(s))
	}
	done := asList(in["setup_done"])
	for _, d := range done[max(0, len(done)-300):] {
		c.SetupDone = append(c.SetupDone, cut(text(d), 60))
	}
	if v, ok := number(in["beat_nudge_ms"]); ok {
		c.BeatNudgeMS = whole(v, -300, 300)
	}
	if ip := strings.TrimSpace(n.text("local_ip", "")); usableIP(ip) {
		c.LocalIP = ip
	}
	if n.err != nil {
		return nil, n.err
	}
	return c, c.parseZones(in)
}

func or(f fields, key string, def any) any {
	if v, ok := f[key]; ok {
		return v
	}
	return def
}

func (c *Config) parseZones(in fields) error {
	if !in.has("zones") {
		main, _ := ParseZone(map[string]any{"name": "Main Array", "subnet": 3.0, "cols": 35.0, "rows": 12.0, "layout": "L", "row_per_universe": true})
		pars, _ := ParseZone(map[string]any{"name": "Example RGB pars (edit me)", "enabled": false, "subnet": 4.0, "cols": 4.0, "layout": "DRGB"})
		c.Zones = []Zone{main, pars}
		return nil
	}
	list, ok := in["zones"].([]any)
	if !ok {
		return errors.New("zones isn't a list")
	}
	c.Zones = []Zone{}
	seen := map[string]bool{}
	for _, v := range list {
		z, err := ParseZone(v)
		if err != nil {
			return fmt.Errorf("zone %q: %w", z.Name, err)
		}
		if seen[z.ID] { // a copied zone gets its own id
			z.ID = NewID()
		}
		seen[z.ID] = true
		c.Zones = append(c.Zones, z)
	}
	return nil
}

func nearestRate(fps float64) int {
	return slices.MinFunc(rates, func(a, b int) int {
		da, db := math.Abs(float64(a)-fps), math.Abs(float64(b)-fps)
		switch {
		case da < db:
			return -1
		case da > db:
			return 1
		}
		return 0
	})
}

// ParseZone checks one zone.
func ParseZone(v any) (Zone, error) {
	f := asFields(v)
	if f == nil {
		return Zone{}, errors.New("not a zone")
	}
	n := &need{in: f}
	z := Zone{
		Name:           n.text("name", "New zone"),
		Enabled:        n.flag("enabled", true),
		IP:             strings.TrimSpace(n.text("ip", "2.0.0.200")),
		Net:            n.whole("net", 0, 0, 127),
		Subnet:         n.whole("subnet", 0, 0, 15),
		Universe:       n.whole("universe", 0, 0, 15),
		StartChannel:   n.whole("start_channel", 1, 1, 512),
		Cols:           n.whole("cols", 1, 1, 512),
		Rows:           n.whole("rows", 1, 1, 512),
		RowPerUniverse: n.flag("row_per_universe", false),
		Serpentine:     n.flag("serpentine", false),
		FlipX:          n.flag("flip_x", false),
		FlipY:          n.flag("flip_y", false),
		Brightness:     n.number("brightness", 1, 0, 1),
		ID:             strings.TrimSpace(n.text("id", "")),
		Area:           cut(strings.TrimSpace(n.text("area", "")), 40),
		Look:           ParseLook(f["look"]),
		Channels:       parseChannels(f["channels"]),
		Spots:          parseSpots(f["spots"]),
		Dead:           parseDead(f["dead"]),
		ByHand:         n.flag("by_hand", false),
		Source:         oneOf(f["source"], "", "booking"),
	}
	z.Layout = strings.Map(func(r rune) rune {
		if strings.ContainsRune("LRGBWDA0", r) {
			return r
		}
		return -1
	}, strings.ToUpper(n.text("layout", "RGB")))
	if z.Layout == "" {
		z.Layout = "L"
	}
	if z.ID == "" {
		z.ID = NewID()
	}
	r := [4]float64{0, 0, 1, 1}
	list := asList(f["region"])
	for i := range min(len(list), 4) {
		v, ok := number(list[i])
		if !ok {
			return z, errors.New("region isn't four numbers")
		}
		r[i] = v
	}
	r[0], r[1] = clamp(r[0], 0, 0.999), clamp(r[1], 0, 0.999)
	z.Region = [4]float64{r[0], r[1], clamp(r[2], 0.001, 1-r[0]), clamp(r[3], 0.001, 1-r[1])}
	if len(z.Channels) > 0 {
		letters := make([]byte, len(z.Channels))
		for i, c := range z.Channels {
			letters[i] = '0'
			if l, ok := jobLetter[c.Job]; ok {
				letters[i] = l
			}
		}
		z.Layout, z.Rows = string(letters), 1
		z.RowPerUniverse, z.Serpentine, z.FlipY = false, false, false
		z.Map = ParseMap(f["map"], z.Cols)
	}
	return z, n.err
}

func parseChannels(v any) []Channel {
	out := []Channel{}
	list := asList(v)
	for _, item := range list[:min(len(list), 512)] {
		f := asFields(item)
		c := Channel{Job: oneOf(f["job"], "fixed", jobs...), Beam: parseBeam(f["beam"])}
		if v, ok := number(f["value"]); ok && (c.Job == "shutter" || c.Job == "speed" || c.Job == "fixed") {
			c.Value = whole(v, 0, 255)
		}
		if v, ok := number(f["degrees"]); ok && (c.Job == "pan" || c.Job == "tilt") {
			c.Degrees = clamp(v, 0, 1080)
		}
		if v, ok := number(f["pixel"]); ok {
			c.Pixel = int(clamp(v, 0, MaxSections))
		}
		if lamp := asFields(f["lamp"]); lamp != nil && c.Job == "fixed" {
			off, ok1 := number(lamp["off"])
			on, ok2 := number(lamp["on"])
			if ok1 && ok2 {
				c.Lamp = &Lamp{whole(off, 0, 255), whole(on, 0, 255)}
			}
		}
		out = append(out, c)
	}
	return out
}

// ParseMap checks a layout for a zone of so many pixels; nil when it doesn't fit.
func ParseMap(v any, pixels int) *Map {
	f := asFields(v)
	list := asList(f["xy"])
	rows, ok1 := number(f["rows"])
	cols, ok2 := number(f["cols"])
	if f == nil || len(list) != pixels || !ok1 || !ok2 {
		return nil
	}
	m := &Map{Rows: int(clamp(rows, 1, maxMapCells)), Cols: int(clamp(cols, 1, maxMapCells)), Gap: [2]float64{1, 1}}
	for _, p := range list {
		xy, ok := pair(p)
		if !ok {
			return nil
		}
		m.XY = append(m.XY, [2]float64{clamp(xy[0], 0, 1), clamp(xy[1], 0, 1)})
	}
	bars, ok1 := number(f["bars"])
	length, ok2 := number(f["len"])
	at := make([][2]int, 0, pixels)
	fits := true
	for _, p := range asList(f["at"]) {
		b, ok := pair(p)
		if !ok {
			return m
		}
		at = append(at, [2]int{int(b[0]), int(b[1])})
		fits = fits && b[0] >= 0 && b[1] >= 0 && int(b[0]) < int(bars) && int(b[1]) < int(length)
	}
	if !ok1 || !ok2 || f["at"] == nil {
		return m
	}
	if fits && len(at) == pixels && bars >= 1 && bars <= maxMapBars && length >= 1 && length <= MaxSections {
		m.Bars, m.Len, m.At = int(bars), int(length), at
	}
	if gap, ok := pair(f["gap"]); ok {
		m.Gap = [2]float64{clamp(gap[0], 1, maxMapCells), clamp(gap[1], 1, maxMapCells)}
	}
	return m
}

func pair(v any) (out [2]float64, ok bool) {
	l := asList(v)
	if len(l) != 2 {
		return out, false
	}
	a, ok1 := number(l[0])
	b, ok2 := number(l[1])
	return [2]float64{a, b}, ok1 && ok2
}

func parseSpots(v any) map[string][][2]float64 {
	out := map[string][][2]float64{}
	for name, aims := range asFields(v) {
		list := asList(aims)
		spots := [][2]float64{}
		for _, a := range list[:min(len(list), 512)] {
			p, ok := pair(a)
			if !ok {
				p = DefaultAim
			}
			spots = append(spots, [2]float64{clamp(p[0], 0, 1), clamp(p[1], 0, 1)})
		}
		out[cut(name, 30)] = spots
	}
	return out
}

// parseDead reads each light's dead zones. A zone whose corners don't read is kept without any, which leaves the head
// dark: better than leaving the zone out.
func parseDead(v any) [][][][2]float64 {
	var out [][][][2]float64
	lights := asList(v)
	for _, l := range lights[:min(len(lights), 512)] {
		zones := [][][2]float64{}
		list, ok := l.([]any)
		if !ok {
			list = []any{nil}
		}
		for _, z := range list[:min(len(list), 32)] {
			corners := [][2]float64{}
			marks := asList(z)
			for _, m := range marks[:min(len(marks), 16)] {
				p, ok := pair(m)
				if !ok {
					corners = [][2]float64{}
					break
				}
				corners = append(corners, [2]float64{clamp(p[0], 0, 1), clamp(p[1], 0, 1)})
			}
			zones = append(zones, corners)
		}
		out = append(out, zones)
	}
	return out
}

// DefaultAim is where a moving head points when nothing says otherwise.
var DefaultAim = [2]float64{0.5, 0}

// ParseScene makes any input a valid scene.
func ParseScene(v any) Scene {
	f := asFields(v)
	s := Scene{ID: text(f["id"]), Name: cut(text(f["name"]), 60), Fade: 2, Looks: map[string]Look{}, RenterOK: truthy(f["renter_ok"])}
	if s.ID == "" {
		s.ID = NewID()
	}
	if s.Name == "" {
		s.Name = "Scene"
	}
	if fade, ok := number(f["fade"]); ok {
		s.Fade = clamp(fade, 0, maxFade)
	}
	for id, l := range asFields(f["looks"]) {
		s.Looks[id] = ParseLook(l)
	}
	if b := asFields(f["beat"]); b != nil {
		s.Beat = new(beat.Parse(b))
	}
	return s
}

// Sections is how many sections each light of a zone has (1 for an ordinary light).
func (z *Zone) Sections() int {
	n := 1
	for _, c := range z.Channels {
		n = max(n, c.Pixel)
	}
	return n
}

// Lights is how many lights a zone has: pixels, unless XI Booking says each has several sections.
func (z *Zone) Lights() int { return max(1, z.Cols/z.Sections()) }

// Units is how many lights can be set one by one, and the pixels each has: 0, 0 for a grid like the main array. A
// single light with sections counts them.
func (z *Zone) Units() (n, per int) {
	switch {
	case len(z.Channels) > 0 && z.Lights() > 1:
		return z.Lights(), z.Cols / z.Lights()
	case z.Rows == 1:
		return z.Cols, 1
	}
	return 0, 0
}

// WhiteOnly is a zone without any colour.
func (z *Zone) WhiteOnly() bool { return !strings.ContainsAny(z.Layout, "RGBWA") }

// Problem says why a zone can't be sent, "" when it can.
func (z *Zone) Problem() string {
	if z.RowPerUniverse || len(z.Channels) > 0 {
		if n := z.Lights(); z.StartChannel-1+n*len(z.Layout) > 512 {
			return fmt.Sprintf("%d x %d channels from channel %d don't fit in 512", n, len(z.Layout), z.StartChannel)
		}
	}
	if z.IP == "" {
		return "no IP"
	}
	if !usableIP(z.IP) {
		return fmt.Sprintf("bad IP %q", z.IP)
	}
	return ""
}

func usableIP(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is4()
}

// Port is the 15-bit Art-Net address of the zone's first universe.
func (z *Zone) Port() int { return z.Net<<8 | z.Subnet<<4 | z.Universe }

// PortName writes an Art-Net address as net:sub:universe.
func PortName(a int) string { return fmt.Sprintf("%d:%d:%d", a>>8&0x7F, a>>4&0x0F, a&0x0F) }

func read(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	for _, wait := range []time.Duration{200, 500, 1000} { // antivirus can hold the file for a moment
		if err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		time.Sleep(wait * time.Millisecond)
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	var v map[string]any
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &v); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	if v["zones"] == nil && v["config_version"] == nil {
		return nil, fmt.Errorf("%s isn't a Pattern Master settings file", path)
	}
	return Parse(v)
}
