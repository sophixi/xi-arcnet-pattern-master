package engine

import (
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/img"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/patterns"
)

func sameLook(a, b *config.Look) bool { return reflect.DeepEqual(a, b) }

func sameLoops(a, b []config.Step) bool {
	return slices.EqualFunc(a, b, func(x, y config.Step) bool { return x.Loops == y.Loops })
}

// mainPicture is the one big picture that zones on "follow" each show a part of.
type mainPicture struct {
	entry   string
	src     *source
	kind    *patterns.Kind
	small   []float64
	big     []float64
	canvas  *img.Image // before contrast and brightness
	shown   *img.Image // after
	resize  img.Resizer
	started bool
}

func (m *mainPicture) close() { m.src.close() }

// Play puts a pattern ("pattern:Noise") or a file on the main picture.
func (e *Engine) Play(entry string) error {
	src := &source{key: entry}
	var kind *patterns.Kind
	if name, ok := strings.CutPrefix(entry, patternPrefix); ok {
		if kind = patterns.Find(name); kind == nil {
			return fmt.Errorf("unknown pattern %s", name)
		}
		if kind.New != nil {
			src.draw = kind.New()
		}
	} else {
		if !slices.Contains(e.Playlist(), entry) {
			return fmt.Errorf("%s isn't in the media folder", filepath.Base(entry))
		}
		var err error
		if src.media, err = openMedia(entry); err != nil {
			return err
		}
	}
	e.main.close()
	e.main.src, e.main.kind, e.main.entry = src, kind, entry
	e.Cfg.LastPlayed = entry
	return nil
}

// Playlist is every pattern, then the media folder.
func (e *Engine) Playlist() []string {
	out := make([]string, 0, len(patterns.All))
	for _, k := range patterns.All {
		out = append(out, patternPrefix+k.Name)
	}
	return append(out, ScanMedia(e.MediaDir())...)
}

// drawMain moves the main picture on, and draws it when a zone shows it.
func (e *Engine) drawMain(dt float64) {
	m, cfg := &e.main, e.Cfg
	wanted, inBeat := e.AsPython, false
	for i := range cfg.Zones {
		z := &cfg.Zones[i]
		if z.Enabled {
			wanted = wanted || e.anyLook(z, isFollow)
			inBeat = inBeat || z.Look.Mode == "follow" && e.Beat.In(z.Area)
		}
	}
	w, h := cfg.CanvasW, cfg.CanvasH
	if m.canvas == nil || m.canvas.W != w || m.canvas.H != h {
		m.canvas, m.started = img.New(w, h, 3), false
	}
	if m.kind != nil {
		if inBeat && dt > 0 {
			dt = e.patternDt
		} else {
			dt *= e.pace
		}
		m.src.t += dt * cfg.PatternSpeed
	}
	if !wanted {
		return
	}
	drawn := !e.Paused || !m.started
	if drawn {
		m.started = true
		e.drawCanvas(dt)
	}
	key := [2]float64{cfg.Contrast, cfg.Brightness}
	if e.look.key != key {
		e.look = table{key, lookTable(cfg.Contrast, cfg.Brightness)}
	} else if !drawn {
		return
	}
	if m.shown == nil || len(m.shown.Pix) != len(m.canvas.Pix) {
		m.shown = img.New(w, h, 3)
	}
	m.shown.W, m.shown.H = w, h
	for i, v := range m.canvas.Pix {
		m.shown.Pix[i] = e.look.v[v]
	}
}

func (e *Engine) drawCanvas(dt float64) {
	m, cfg := &e.main, e.Cfg
	if m.kind != nil {
		e.drawMainPattern()
		return
	}
	f := m.src.media.frame(dt, frameSpec{cfg.CanvasW, cfg.CanvasH, cfg.Fit, cfg.PanSpeed, cfg.PanDir})
	copy(m.canvas.Pix, f.Pix)
	if cfg.Grayscale {
		for p := range slices.Chunk(m.canvas.Pix, 3) {
			l := img.Luma(p[0], p[1], p[2])
			p[0], p[1], p[2] = l, l, l
		}
	}
}

func (e *Engine) drawMainPattern() {
	m, cfg := &e.main, e.Cfg
	w, h := cfg.CanvasW, cfg.CanvasH
	rows, cols := 12, 35 // the first zone's: one cell a bulb
	for i := range cfg.Zones {
		if z := &cfg.Zones[i]; z.Enabled {
			rows, cols = z.Rows, z.Cols
			break
		}
	}
	pw, ph, mode := cols, rows, img.Nearest
	if !m.kind.Grid && m.kind.Wall == nil { // smooth: 4 x 4 for every bulb, then made bigger, is as good as drawing it all
		pw, ph, mode = min(w, max(16, cols*4)), min(h, max(16, rows*4)), img.Linear
	}
	if len(m.small) != pw*ph {
		m.small = make([]float64, pw*ph)
	}
	if len(m.big) != w*h {
		m.big = make([]float64, w*h)
	}
	if m.kind.Wall != nil {
		d := newDrawing(drawingKey{kind: m.kind, mirror: "none", rows: rows, cols: cols})
		for i := range m.small {
			m.small[i] = m.kind.Wall(m.src.t, cfg.PatternScale, d.wall, i)
		}
	} else {
		m.src.draw.Draw(m.small, ph, pw, patterns.Ctx{T: m.src.t, Scale: cfg.PatternScale, Offset: 1, Gap: [2]float64{1, 1}})
	}
	m.resize.Floats(m.big, m.small, pw, ph, w, h, mode)
	for i, v := range m.big {
		g := uint8(min(max(v, 0), 1) * 255)
		m.canvas.Pix[i*3], m.canvas.Pix[i*3+1], m.canvas.Pix[i*3+2] = g, g, g
	}
}

// shareKey is what makes two zones show parts of one picture.
type shareKey struct {
	area, slot    string
	rows, cols    int
	pattern       string
	speed, scale  float64
	turn          int
	reverse       bool
	offset        float64
	across, bends bool
}

// picture is a pattern as drawn this frame: its cells, or only its clock for a pattern made for the wall.
type picture struct {
	v []float64
	t float64
}

// frame is one job of a tick: zones drawn one after another that may share pictures.
type frame struct {
	*Engine
	dt        float64
	real      float64 // the same, also while paused
	pictures  map[shareKey]*picture
	songClock *float64 // while drawing a song's show: the clock its looks run on, instead of the time that has passed
}

// zone draws one zone and turns it into channel values.
func (f *frame) zone(z *config.Zone) {
	st := f.zones[z.ID]
	defer func() { // whatever goes wrong in one zone, the others keep playing
		if err := recover(); err != nil {
			f.Report("%s: %v", z.Name, err)
			st.grid, st.enc = newLight(z.Cols, z.Rows), nil
		}
	}()
	aiming := f.Aim != nil && f.Aim.Zone == z.ID && f.Clock() < f.Aim.Until
	var grid *light
	if t := f.testGrid(z); t != nil {
		grid = lightOf(t)
	} else if aiming { // beams on, so people can see where they point
		grid = newLight(z.Cols, z.Rows)
		if a := f.Aim; a.Solo && a.Light >= 0 && a.Light < z.Lights() {
			secs := z.Sections()
			fill(grid.Pix[a.Light*secs*3:(a.Light+1)*secs*3], 255)
		} else {
			fill(grid.Pix, 255)
		}
	} else {
		if grid = f.output(z, st); f.waits(z) {
			clear(grid.Pix)
		}
		f.flash(z, grid)
	}
	if f.Blackout {
		clear(grid.Pix)
	}
	st.grid = grid
	if z.Problem() != "" {
		return
	}
	if len(z.Channels) == 0 {
		st.enc = encodePixels(grid, z.Layout, f.curve, !f.AsPython)
		return
	}
	look := f.stepNow(&z.Look, st.started)
	aims := func() [][2]float64 { return f.aims(z, st, look) }
	if f.waits(z) {
		look = &config.Look{Mode: "off", Switch: "keep", Aim: look.Aim}
		if !aiming && len(st.facing) == z.Lights() {
			aims = func() [][2]float64 { return st.facing } // dark, and the heads stay where they are
		}
	}
	if look.Switch != "keep" {
		st.relay = look.Switch == "on"
	}
	haze := look.Haze
	if look.Mode == "off" {
		haze = 0
	}
	st.enc = encodeJobs(grid, z.Channels, z.Sections(), f.curve, !f.AsPython, aims(), f.beams(z, st, look), haze, st.relay)
	if t := f.Test; f.testing(z) && atLeast0(t.Light, z.Lights()) && atLeast0(t.Channel, len(z.Channels)) {
		clear(st.enc)                           // every channel of the group at 0 except the one being checked
		if z.Channels[*t.Channel].Lamp == nil { // full would reset the light
			st.enc[*t.Light*len(z.Channels)+*t.Channel] = 255
		}
	}
	f.keepDark(z, st)
	f.lamps(z, st.enc)
}

func fill[T uint8 | float32](p []T, v T) {
	for i := range p {
		p[i] = v
	}
}

func (f *frame) testing(z *config.Zone) bool {
	return f.Test != nil && f.Test.Zone == z.ID && f.Clock() < f.Test.Until
}

// testGrid lights each light white in turn, then all of them; one light blinks. nil when no test runs on this zone.
// Lights count left to right as XI Booking lists them: a reversed chain is turned on the way out.
func (f *frame) testGrid(z *config.Zone) *img.Image {
	if !f.testing(z) {
		return nil
	}
	t, at := f.Test, f.Clock()-f.Test.Start
	g := img.New(z.Cols, z.Rows, 3)
	step := int(max(0, at) / testStep)
	if len(z.Channels) == 0 { // a zone made by hand: row by row (the first pixel brightest), then column by column
		step %= z.Rows + z.Cols
		for i := range z.Rows * z.Cols {
			r, c := i/z.Cols, i%z.Cols
			switch {
			case r == step && c == 0, c == step-z.Rows:
				fill(g.Pix[i*3:i*3+3], 255)
			case r == step:
				fill(g.Pix[i*3:i*3+3], 90)
			}
		}
		return g
	}
	n, secs := z.Lights(), z.Sections()
	light := func(k int) { fill(g.Pix[k*secs*3:(k+1)*secs*3], 255) }
	switch {
	case t.Light != nil:
		if atLeast0(t.Light, n) && t.Channel == nil && math.Mod(at, 0.5) < 0.3 {
			light(*t.Light)
		}
	case step < n:
		light(step)
	default:
		fill(g.Pix, 255)
	}
	return g
}

// flash holds lights at full white (times the master) until let go or time runs out.
func (f *frame) flash(z *config.Zone, g *light) {
	if f.Flash == nil || f.Mono() >= f.Flash.Until {
		return
	}
	lights, ok := f.Flash.Zones[z.ID]
	if !ok {
		return
	}
	full := float32(255 * f.Cfg.MasterLevel)
	if f.AsPython {
		full = float32(uint8(full))
	}
	n, per := z.Units()
	if lights == nil || n == 0 {
		fill(g.Pix, full)
		return
	}
	for _, l := range lights {
		if l >= 0 && l < n {
			fill(g.Pix[l*per*3:(l+1)*per*3], full)
		}
	}
}

// aims is the pan and tilt of each light: the aim pad, else the look's spot or sweep, else Parked.
// A motion moves them around that.
func (f *frame) aims(z *config.Zone, st *zoneState, look *config.Look) [][2]float64 {
	n := z.Lights()
	aim := f.Aim
	if aim != nil && (aim.Zone != z.ID || f.Clock() >= aim.Until) {
		aim = nil
	}
	moving := st.swings != nil || look.Moves()
	if len(z.Spots) == 0 && aim == nil && look.Pos == nil && !moving {
		st.pointed, st.facing = nil, nil
		return nil
	}
	spot := func(name string, i int) [2]float64 {
		a := z.Spots[name]
		if len(a) == 0 {
			a = z.Spots[parked]
		}
		if len(a) == 0 {
			return config.DefaultAim
		}
		return a[min(i, len(a)-1)]
	}
	var names []string
	for _, name := range strings.Split(look.Aim, "|") {
		if _, ok := z.Spots[name]; ok {
			names = append(names, name)
		}
	}
	from, to, k := parked, parked, 0.0
	if len(names) > 0 {
		from, to = names[0], names[0]
	}
	if leg := sweepLeg[look.Sweep]; leg > 0 && len(names) > 1 {
		t := st.sweep + f.dt
		st.sweep = math.Mod(t, leg*float64(len(names)))
		at := int(t / leg)
		from, to = names[at%len(names)], names[(at+1)%len(names)]
		k = (1 - math.Cos(math.Pi*math.Mod(t, leg)/leg)) / 2 // ease in and out
	}
	out := make([][2]float64, n)
	glide := look.MoveTime / 3 // most of the way in that time
	if look.Sweep == 1 || look.Sweep == 2 {
		glide = 0 // a sweep has its own pace
	}
	for i := range out {
		a, b := spot(from, i), spot(to, i)
		if look.Sweep == config.SweepSplit && len(names) > 0 {
			a = spot(names[i%len(names)], i)
			b = a
		}
		out[i] = [2]float64{a[0] + (b[0]-a[0])*k, a[1] + (b[1]-a[1])*k}
		if name, ok := look.SpotOf[i]; ok {
			out[i] = spot(name, i)
		}
		slow := glide
		if p, ok := look.Pos[i]; ok { // a finger's moves come a few times a second: go there smoothly
			out[i], slow = p, max(glide, pointGlide)
		}
		if slow > 0 && len(st.pointed) == n {
			was, by := st.pointed[i], min(1, f.dt/slow)
			out[i] = [2]float64{was[0] + (out[i][0]-was[0])*by, was[1] + (out[i][1]-was[1])*by}
		}
		if aim != nil && (aim.Light < 0 || aim.Light == i) {
			out[i] = [2]float64{aim.Pan, aim.Tilt}
		}
	}
	st.pointed = append(st.pointed[:0], out...)
	if moving {
		f.swings(z, st, look, out)
	}
	st.facing = append(st.facing[:0], out...)
	return out
}

// beams is the look each light's strobe, gobo, colour wheel and so on go by; nil = open and white, for a light that's
// being tested, flashed or aimed. No list at all when none of the channels can do any of it.
func (f *frame) beams(z *config.Zone, st *zoneState, look *config.Look) []*config.Look {
	if !slices.ContainsFunc(z.Channels, func(c config.Channel) bool { return c.Beam != nil }) {
		return nil
	}
	out := make([]*config.Look, z.Lights())
	if f.testing(z) || f.Aim != nil && f.Aim.Zone == z.ID && f.Clock() < f.Aim.Until {
		return out
	}
	for i := range out {
		out[i] = look
	}
	flashed, on, flash := []int(nil), false, (*config.Look)(nil)
	if f.Flash != nil && f.Mono() < f.Flash.Until {
		flashed, on = f.Flash.Zones[z.ID]
		if f.Flash.Strobe > 0 {
			flash = &config.Look{Mode: "off", Beam: map[string]float64{"strobe": f.Flash.Strobe}} // the wheel stays open
		}
	}
	if len(out) == 1 { // its picks and flashes count sections
		if on {
			out[0] = flash
		}
		return out
	}
	slot := slices.Repeat([]string{"cur"}, len(out))
	for i := range look.Picks {
		for _, l := range look.Picks[i].Lights {
			if l < len(out) {
				out[l], slot[l] = &look.Picks[i].Look, "cur/"+strconv.Itoa(i)
			}
		}
	}
	if slices.ContainsFunc(z.Channels, func(c config.Channel) bool { return c.Beam != nil && c.Beam.Kind == "wheel" }) {
		for i := range out {
			out[i] = f.ownColour(z, st.drawings[slot[i]], out[i], i*z.Sections())
		}
	}
	for i := range out {
		if on && (flashed == nil || slices.Contains(flashed, i)) {
			out[i] = flash
		}
	}
	return out
}

// ownColour is the look with the colour a pattern gives this light as its main one, for colour wheels: a gradient then
// has each head on its own colour. Not when the colours go by brightness or change fast: a wheel can't keep up.
func (f *frame) ownColour(z *config.Zone, d *keptDrawing, look *config.Look, pixel int) *config.Look {
	if look.Mode != "pattern" || len(look.Colors) == 0 || look.ColorBy == "brightness" || look.ColorEvery > 0 && look.ColorEvery < 1 || d == nil || pixel >= len(d.d.x) {
		return look
	}
	pal := []patterns.RGB{toRGB(look.Color)}
	for _, c := range look.Colors {
		pal = append(pal, toRGB(c))
	}
	clock := f.colourClock
	if f.Beat.In(z.Area) || look.Wide && f.Beat.On { // as the pattern itself
		clock = f.beatClock
	}
	c := patterns.NewPaint(pal, look.Amounts, patterns.RGB{}, look.ColorBy, look.ColorEvery, look.ColorBlend != "hard", 0, 1, clock).
		Light(1, d.d.x[pixel], d.d.y[pixel], d.d.unit[pixel], d.d.own[pixel])
	own := *look
	own.Color = fmt.Sprintf("#%02x%02x%02x", int(min(max(c[0], 0), 255)), int(min(max(c[1], 0), 255)), int(min(max(c[2], 0), 255)))
	return &own
}

// output is the zone's look with any fade, its trim, the dimmers and Beat sync.
func (f *frame) output(z *config.Zone, st *zoneState) *light {
	fd, look := st.fade, &z.Look
	k := 1.0
	if fd != nil {
		fd.t += f.dt
		if k = min(1, fd.t/fd.dur); k >= 1 {
			st.fade = nil
		}
		if fd.levelOnly {
			look = new(z.Look)
			look.Level = fd.from.Level + (z.Look.Level-fd.from.Level)*k
		}
	}
	grid := f.layered(z, st, look, "cur", st.started)
	if fd != nil && !fd.levelOnly {
		if k >= 1 {
			st.drop("old")
		} else {
			prev := f.layered(z, st, &fd.from, "old", fd.start)
			mix(grid, prev, k)
			f.whole(grid, 0.5)
		}
	}
	level := z.Brightness * f.Cfg.MasterLevel
	if l, ok := f.Cfg.AreaLevels[z.Area]; ok {
		level *= l
	}
	pulse := 1.0
	if f.Beat.In(z.Area) {
		phase, ok := f.Tracker.Phase(f.Beat.Bar)
		pulse = f.Beat.Level(phase, ok)
	}
	dim(grid, level*pulse)
	f.whole(grid, 0)
	return f.withSong(z, st, grid, level) // a song's show has pulses of its own
}

// layered is everything a look can hold: its timeline, then single lights and their own brightness.
func (f *frame) layered(z *config.Zone, st *zoneState, look *config.Look, slot string, start float64) *light {
	look = f.stepNow(look, start)
	grid := f.plain(z, st, look, slot)
	n, per := z.Units()
	if n == 0 {
		return grid
	}
	part := func(g *light, l int) []float32 { return g.Pix[l*per*3 : (l+1)*per*3] }
	for i := range look.Picks {
		p := &look.Picks[i]
		own := f.plain(z, st, &p.Look, slot+"/"+strconv.Itoa(i))
		for _, l := range p.Lights {
			if l < n {
				copy(part(grid, l), part(own, l))
			}
		}
	}
	for l, level := range look.LightLevels {
		if l < n {
			dimAll(part(grid, l), level)
		}
	}
	return f.whole(grid, 0)
}

func rgbOf(hex string) (c [3]uint8) {
	n, _ := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	return [3]uint8{uint8(n >> 16), uint8(n >> 8), uint8(n)}
}

func toRGB(hex string) patterns.RGB {
	c := rgbOf(hex)
	return patterns.RGB{float64(c[0]), float64(c[1]), float64(c[2])}
}

// source is what a slot plays from: the one it has when it's still the same thing, else a new one.
func (st *zoneState) source(slot, key string, start func() (*source, error)) (*source, error) {
	s := st.sources[slot]
	if s != nil && s.key == key {
		return s, nil
	}
	s.close()
	delete(st.sources, slot)
	s, err := start()
	if err != nil {
		return nil, err
	}
	s.key = key
	st.sources[slot] = s
	return s, nil
}

// plain is one look of one zone, before trims and dimmers. A zone with a layout draws the look on its area's grid, then
// each pixel takes the colour where it hangs.
func (f *frame) plain(z *config.Zone, st *zoneState, look *config.Look, slot string) *light {
	colour := !z.WhiteOnly()
	switch look.Mode {
	case "off":
		return newLight(z.Cols, z.Rows)
	case "solid":
		c := [3]uint8{255, 255, 255}
		if colour {
			c = rgbOf(look.Color)
		}
		g := newLight(z.Cols, z.Rows)
		for i := range g.Pix {
			g.Pix[i] = float32(c[i%3])
		}
		dim(g, look.Level)
		return f.whole(g, 0)
	case "pattern":
		return f.pattern(z, st, look, slot)
	}
	rows, cols := z.Rows, z.Cols
	if m := z.Map; m != nil {
		if rows, cols = m.Rows, m.Cols; look.Mode != "draw" {
			rows, cols = finer(rows), finer(cols)
		}
	}
	var g *img.Image
	switch look.Mode {
	case "follow":
		g = f.follow(z, st, rows, cols)
	case "draw":
		s, _ := st.source(slot, "draw "+look.Pixels, func() (*source, error) { return &source{}, nil })
		s.scroll += f.dt * look.Speed * scrollCols
		at := 0.0
		if look.Speed > 0 {
			at = s.scroll
		}
		c := [3]uint8{255, 255, 255}
		if colour {
			c = rgbOf(look.Color)
		}
		g = drawWords(look.Pixels, rows, cols, at, c)
	case "media":
		g = f.media(z, st, look, slot, rows, cols)
	}
	if z.Map != nil {
		out := img.New(z.Cols, z.Rows, 3)
		for i, p := range z.Map.XY {
			at := nearestCell(p[1], rows)*cols + nearestCell(p[0], cols)
			copy(out.Pix[i*3:i*3+3], g.Pix[at*3:])
		}
		g = out
	}
	out := lightOf(g)
	dim(out, look.Level)
	return f.whole(out, 0)
}

// follow is the zone's part of the main picture.
func (f *frame) follow(z *config.Zone, st *zoneState, rows, cols int) *img.Image {
	from := f.main.shown
	g := img.New(cols, rows, 3)
	round := func(v float64) int { return int(math.RoundToEven(v)) }
	w, h, r := float64(from.W), float64(from.H), z.Region
	x0, y0 := round(r[0]*w), round(r[1]*h)
	x1, y1 := min(max(x0+1, round((r[0]+r[2])*w)), from.W), min(max(y0+1, round((r[1]+r[3])*h)), from.H)
	if x1 <= x0 || y1 <= y0 {
		return g
	}
	crop := from
	if x1-x0 != from.W || y1-y0 != from.H {
		crop = img.New(x1-x0, y1-y0, 3)
		for y := range crop.H {
			copy(crop.Pix[y*crop.W*3:(y+1)*crop.W*3], from.Pix[((y+y0)*from.W+x0)*3:])
		}
	}
	st.resize.Image(g, crop, img.Area)
	if f.Cfg.Tint > 0 && !z.WhiteOnly() { // toward the tint, keeping each pixel's brightness
		hue, amount := uint8(int(f.Cfg.Hue/2)%180), uint8(round(f.Cfg.Tint*255))
		for p := range slices.Chunk(g.Pix, 3) {
			p[0], p[1], p[2] = img.Hue(hue, amount, img.Luma(p[0], p[1], p[2]))
		}
	}
	return g
}

// drawWords is one frame of a drawing: still ones sit in the middle, scrolling ones come in from the right and leave on
// the left, with a zone's width of dark between repeats.
func drawWords(pixels string, rows, cols int, scroll float64, c [3]uint8) *img.Image {
	g := img.New(cols, rows, 3)
	if pixels == "" {
		return g
	}
	lines := strings.Split(pixels, "/")
	w, h := len(lines[0]), len(lines)
	top, left := floorDiv(rows-h, 2), floorDiv(cols-w, 2)
	if scroll > 0 {
		left = cols - int(math.Mod(math.Floor(scroll), float64(w+cols)))
	}
	for y := max(0, -top); y < h && y+top < rows; y++ {
		for x := max(0, -left); x < w && x+left < cols; x++ {
			v := float64(lines[y][x]-'0') / 9
			at := ((y+top)*cols + x + left) * 3
			for i := range 3 {
				g.Pix[at+i] = uint8(float64(c[i])*v + 0.5)
			}
		}
	}
	return g
}

func floorDiv(a, b int) int { return int(math.Floor(float64(a) / float64(b))) }

// media is a picture or video from the media folder. A missing file is dark, and the show keeps running.
func (f *frame) media(z *config.Zone, st *zoneState, look *config.Look, slot string, rows, cols int) *img.Image {
	g := img.New(cols, rows, 3)
	path := filepath.Join(f.MediaDir(), look.Media)
	if until, bad := f.badMedia.Load(path); look.Media == "" || bad && time.Now().Before(until.(time.Time)) {
		return g
	}
	still := look.Speed <= 0 && slices.Contains(imageTypes, fileType(path))
	key := "media " + path
	if still {
		key = fmt.Sprintf("still %dx%d %s", rows, cols, path)
	}
	s, err := st.source(slot, key, func() (*source, error) {
		if still {
			pic, err := stillImage(path, rows, cols)
			return &source{still: pic}, err
		}
		m, err := openMedia(path)
		return &source{media: m}, err
	})
	if err != nil {
		f.Report("%s: %v", z.Name, err)
		f.badMedia.Store(path, time.Now().Add(mediaRetry)) // not on every frame: opening is slow
		return g
	}
	if still {
		copy(g.Pix, s.still.Pix)
		return g
	}
	speed := f.Cfg.PanSpeed
	if speed == 0 {
		speed = 0.15
	}
	spec := frameSpec{max(16, cols*4), max(16, rows*4), f.Cfg.Fit, speed * look.Speed, f.Cfg.PanDir}
	st.resize.Image(g, s.media.frame(f.dt, spec), img.Area)
	return g
}

// pattern is a pattern's brightness light by light, then the look's colours.
func (f *frame) pattern(z *config.Zone, st *zoneState, look *config.Look, slot string) *light {
	kind := patterns.Find(look.Pattern)
	key := drawingKey{kind: kind, turn: look.Turn, mirror: look.Mirror, m: z.Map, rows: z.Rows, cols: z.Cols}
	venue := f.Venue[z.ID]
	wide := look.Wide && venue != nil && len(venue.XY) == z.Rows*z.Cols
	if wide {
		key.m = venue
	}
	kept := st.drawings[slot]
	if kept == nil || kept.key != key {
		made := key
		if wide && key.mirror != "none" { // mirrored across the whole venue
			made.m, made.mirror = foldMap(venue, key.mirror), "none"
		}
		kept = &keptDrawing{key, newDrawing(made)}
		st.drawings[slot] = kept
	}
	d := kept.d
	inBeat := f.Beat.In(z.Area)
	if wide { // one picture everywhere, so it can't move to the beat in some areas only
		inBeat = f.Beat.On
	}
	dt := f.dt * f.pace
	if inBeat && dt > 0 {
		dt = f.patternDt
	}
	// lights of one area with a layout and the same pattern share one picture, so it runs across all of them
	share := shareKey{z.Area, slot, d.rows, d.cols, look.Pattern, look.Speed, look.Scale, look.Turn, look.Reverse, look.Offset, d.across, false}
	if wide {
		share.bends = true
		if f.songClock == nil {
			share.area, share.slot = "", ""
		}
	}
	var pic *picture
	if key.m != nil {
		pic = f.pictures[share]
	}
	if pic == nil {
		start := func() (*source, error) {
			s := &source{}
			if f.songClock != nil {
				s.draw = kind.Seeded()
			} else if kind.New != nil {
				s.draw = kind.New()
			}
			return s, nil
		}
		var s *source
		if wide && f.songClock == nil {
			s = f.wideSource(share, start)
		} else {
			s, _ = st.source(slot, "pattern "+look.Pattern, start)
		}
		s.t += dt * look.Speed
		if f.songClock != nil {
			s.t = *f.songClock * look.Speed
		}
		pic = &picture{t: s.t}
		if kind.Wall == nil {
			pic.v = f.drawPattern(st, s, kind, d, look, key.m != nil)
		}
		if key.m != nil {
			f.pictures[share] = pic
		}
	}
	g := newLight(z.Cols, z.Rows)
	white := z.WhiteOnly()
	var paint *patterns.Paint
	if !white {
		pal := []patterns.RGB{toRGB(look.Color)}
		for _, c := range look.Colors {
			pal = append(pal, toRGB(c))
		}
		clock := f.colourClock
		if inBeat {
			clock = f.beatClock
		}
		if f.songClock != nil {
			clock = *f.songClock
		}
		paint = patterns.NewPaint(pal, look.Amounts, toRGB(look.Color2), look.ColorBy, look.ColorEvery, look.ColorBlend != "hard",
			look.Low, look.High, clock)
	}
	for i := range z.Rows * z.Cols {
		var v float64
		if kind.Wall != nil {
			v = min(max(kind.Wall(pic.t, look.Scale, d.wall, i), 0), 1)
		} else {
			v = pic.v[d.cell[i]]
		}
		var c patterns.RGB
		if white {
			lit := 255 * (look.Low + (look.High-look.Low)*v)
			c = patterns.RGB{lit, lit, lit}
		} else {
			c = paint.Light(v, d.x[i], d.y[i], d.unit[i], d.own[i])
		}
		for k := range 3 {
			g.Pix[i*3+k] = float32(min(max(c[k], 0), 255))
		}
	}
	f.whole(g, 0.5)
	dim(g, look.Level)
	return f.whole(g, 0)
}

// drawPattern is the pattern's cells, 0 to 1.
func (f *frame) drawPattern(st *zoneState, s *source, kind *patterns.Kind, d *drawing, look *config.Look, mapped bool) []float64 {
	c := patterns.Ctx{T: s.t, Scale: look.Scale, Upright: d.upright, Across: d.across, Offset: look.Offset, Gap: d.gap}
	if look.Reverse && kind.Reverses {
		c.T = -c.T
	}
	v := make([]float64, d.rows*d.cols)
	if kind.Grid {
		s.draw.Draw(v, d.rows, d.cols, c)
	} else {
		by := 4 // drawn finer, then each light takes the average around it
		if mapped {
			by /= mapDetail
		}
		h, w := max(4, d.rows*by), max(4, d.cols*by)
		big := make([]float64, h*w)
		s.draw.Draw(big, h, w, c)
		st.resize.Floats(v, big, w, h, d.cols, d.rows, img.Area)
	}
	for i := range v {
		v[i] = min(max(v[i], 0), 1)
	}
	return v
}

// wideSource is the pattern behind a venue-wide picture. It belongs to no zone, so it carries on when some areas change,
// and the same pattern with new settings starts from where the last one was. Only one job at a time comes here: zones
// with a venue-wide look are all in the same one.
func (f *frame) wideSource(key shareKey, start func() (*source, error)) *source {
	var last *source
	for _, w := range f.wide {
		if w.key == key {
			w.used = true
			return w.src
		}
		if w.key.pattern == key.pattern {
			last = w.src
		}
	}
	src, _ := start()
	if last != nil {
		src = last.clone()
	}
	f.wide = append(f.wide, &wideSource{key, src, true})
	return src
}
