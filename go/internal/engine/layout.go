package engine

import (
	"maps"
	"math"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/patterns"
)

const (
	mapDetail = 2 // soft patterns, pictures and video are drawn this much finer than a layout's grid
	turnLanes = 8 // patterns that run along bars, turned on lights without bars: this many lines across
)

// drawing is everything about a pattern on a zone that stays the same from frame to frame: the grid it's drawn on and
// where each pixel is on it. Worked out once, until the look's pattern, turn or mirror or the zone's lights change.
type drawing struct {
	rows, cols int
	cell       []int     // each pixel's cell of the grid
	x, y       []float64 // each pixel's place 0-1, for colours
	unit, own  []int     // its bar, and a number of its own
	gap        [2]float64
	upright    bool
	across     bool
	wall       *patterns.Wall
}

type drawingKey struct {
	kind       *patterns.Kind
	turn       int
	mirror     string
	m          *config.Map
	rows, cols int
}

func nearestCell(v float64, n int) int { return int(math.Floor(v*float64(n-1) + 0.5)) }

func newDrawing(k drawingKey) *drawing {
	n := k.rows * k.cols
	d := &drawing{x: make([]float64, n), y: make([]float64, n), unit: make([]int, n), own: make([]int, n),
		cell: make([]int, n), gap: [2]float64{1, 1}, upright: k.m != nil || k.kind.Along && k.turn%180 != 0}
	from := copies(k)
	for i, f := range from {
		d.x[i], d.y[i], d.unit[i], d.own[i] = placeOf(k, f)
	}
	if k.m != nil {
		d.gap = k.m.Gap
	}
	quarter := (k.turn + 45) / 90 % 4 // on bars a pattern goes one of four ways: along every bar, or from bar to bar
	switch {
	case k.kind.Wall != nil:
		d.wall = wallPlaces(k, from, quarter == 2)
	case k.kind.Along && k.m != nil && k.m.Len > 1:
		if k.kind.Fixed {
			quarter = 0
		}
		if d.across = quarter%2 == 1; d.across {
			upright, steps, step := barLines(k.m)
			d.rows, d.cols = 1, steps
			for i, f := range from {
				d.cell[i] = step[f]
				if (quarter == 1) == upright { // clockwise: from down to left, from right to down
					d.cell[i] = steps - 1 - step[f]
				}
			}
			break
		}
		d.rows, d.cols = k.m.Bars, k.m.Len
		for i, f := range from {
			at := k.m.At[f][0]*d.cols + k.m.At[f][1]
			if quarter == 2 {
				at = d.rows*d.cols - 1 - at
			}
			d.cell[i] = at
		}
	default:
		d.onGrid(k)
	}
	return d
}

// onGrid draws on the area's own grid, turned if the look says so.
func (d *drawing) onGrid(k drawingKey) {
	rows, cols := k.rows, k.cols
	if k.m != nil {
		rows, cols = k.m.Rows, k.m.Cols
	}
	at := func(i int) (float64, float64) { return d.x[i], d.y[i] }
	if k.turn != 0 {
		sin, cos := math.Sincos(float64(k.turn) * math.Pi / 180)
		as, ac := math.Abs(sin), math.Abs(cos)
		d.gap = [2]float64{d.gap[0]*ac + d.gap[1]*as, d.gap[0]*as + d.gap[1]*ac}
		sin, cos = math.Round(sin*1e9)/1e9, math.Round(cos*1e9)/1e9
		as, ac = math.Abs(sin), math.Abs(cos)
		w, h := float64(cols-1), float64(rows-1)
		wide, high := w*ac+h*as, w*as+h*ac // the picture has to cover the whole turned area
		at = func(i int) (u, v float64) {
			px, py := (d.x[i]-0.5)*w, (d.y[i]-0.5)*h
			u, v = 0.5, 0.5
			if wide > 1e-6 {
				u = min(max((px*cos+py*sin)/wide+0.5, 0), 1)
			}
			if high > 1e-6 {
				v = min(max((py*cos-px*sin)/high+0.5, 0), 1)
			}
			return u, v
		}
		rows, cols = int(math.Floor(high+0.5))+1, int(math.Floor(wide+0.5))+1
		if k.kind.Along && k.turn%180 != 0 {
			rows = min(rows, turnLanes)
		}
	}
	if k.m != nil && !k.kind.Grid {
		rows, cols = finer(rows), finer(cols)
	}
	d.rows, d.cols = rows, cols
	for i := range d.cell {
		u, v := at(i)
		d.cell[i] = nearestCell(v, rows)*cols + nearestCell(u, cols)
	}
}

func finer(n int) int {
	if n == 1 {
		return 1
	}
	return n * mapDetail
}

// placeOf is a pixel's place 0-1, its bar and a number of its own. One bar on its own counts light by light.
func placeOf(k drawingKey, i int) (x, y float64, unit, own int) {
	if k.m != nil {
		at := [2]int{i, 0}
		if k.m.At != nil {
			at = k.m.At[i]
		}
		unit = at[0]
		if k.m.Bars == 1 {
			unit = at[1]
		}
		return k.m.XY[i][0], k.m.XY[i][1], unit, at[0]*1000 + at[1]
	}
	r, c := i/k.cols, i%k.cols
	x, y, unit = float64(c)/float64(max(1, k.cols-1)), 0.5, c
	if k.rows > 1 {
		y, unit = float64(r)/float64(k.rows-1), r
	}
	return x, y, unit, r*1000 + c
}

// copies is, for each pixel, the pixel whose place, bar and colour it takes: itself, or with a mirror the one it
// copies (sides: the right half copies the left; ends: the bottom copies the top).
func copies(k drawingKey) []int {
	out := make([]int, k.rows*k.cols)
	sides, ends := k.mirror == "sides" || k.mirror == "both", k.mirror == "ends" || k.mirror == "both"
	for i := range out {
		out[i] = i
		if !sides && !ends {
			continue
		}
		if k.m == nil {
			r, c := i/k.cols, i%k.cols
			if ends {
				r = min(r, k.rows-1-r)
			}
			if sides {
				c = min(c, k.cols-1-c)
			}
			out[i] = r*k.cols + c
			continue
		}
		fold := func(v float64, on bool) float64 {
			if on && v > 0.5+1e-6 {
				return 1 - v
			}
			return v
		}
		x, y := fold(k.m.XY[i][0], sides), fold(k.m.XY[i][1], ends)
		best := math.Inf(1)
		for j, p := range k.m.XY { // the nearest pixel to the mirrored spot, the first when two are as near
			dx, dy := x-p[0], y-p[1]
			if d := math.Floor((dx*dx+dy*dy)*1e6 + 0.5); d < best {
				best, out[i] = d, j
			}
		}
	}
	return out
}

// barLines is for patterns that run from bar to bar: whether the bars are upright, how many steps there are from one
// side to the other, and each pixel's step. Bars that hang above each other share one.
func barLines(m *config.Map) (upright bool, steps int, step []int) {
	var size [2]float64
	for _, ends := range barEnds(m) {
		size[0] += ends[1][0] - ends[0][0]
		size[1] += ends[1][1] - ends[0][1]
	}
	upright = size[1]*float64(m.Rows-1) > size[0]*float64(m.Cols-1)
	side, cells := 0, m.Cols
	if !upright {
		side, cells = 1, m.Rows
	}
	steps = int(math.Floor(float64(cells-1)/max(1, m.Gap[side])+0.5)) + 1
	for _, p := range m.XY {
		step = append(step, nearestCell(p[side], steps))
	}
	return upright, steps, step
}

// barEnds is the smallest and largest x and y of every bar.
func barEnds(m *config.Map) map[int][2][2]float64 {
	out := map[int][2][2]float64{}
	for i, p := range m.XY {
		e, ok := out[m.At[i][0]]
		if !ok {
			e = [2][2]float64{p, p}
		}
		for k := range 2 {
			e[0][k], e[1][k] = min(e[0][k], p[k]), max(e[1][k], p[k])
		}
		out[m.At[i][0]] = e
	}
	return out
}

// wallPlaces is where every pixel hangs, for the patterns made for the wall. Bars lying flat count from left to right,
// as if the wall were on its side. Without bars every column of lights is a bar; in a single line of lights the middle
// counts as the top and the sides as the bottom.
func wallPlaces(k drawingKey, from []int, flip bool) *patterns.Wall {
	n := len(from)
	a, y, p, col, low := make([]float64, n), make([]float64, n), make([]float64, n), make([]float64, n), make([]float64, n)
	yes := func(b bool) float64 {
		if b {
			return 1
		}
		return 0
	}
	w := &patterns.Wall{Flip: flip}
	if k.m != nil && k.m.Len > 1 && k.m.Bars > 1 {
		upright, steps, step := barLines(k.m)
		w.N = float64(steps)
		type sum struct{ a, y, n float64 }
		sums := map[int]sum{}
		for i, xy := range k.m.XY {
			if a[i], y[i] = xy[0], xy[1]; !upright {
				a[i], y[i] = xy[1], xy[0]
			}
			p[i], col[i] = float64(k.m.At[i][1])/float64(k.m.Len-1), float64(step[i])
			s := sums[k.m.At[i][0]]
			sums[k.m.At[i][0]] = sum{s.a + a[i], s.y + y[i], s.n + 1}
		}
		ends, side := barEnds(k.m), 1
		if !upright {
			side = 0
		}
		for i := range low {
			b := k.m.At[i][0]
			s, e := sums[b], ends[b]
			if e[1][side]-e[0][side] > 0.5 { // one row of bars reaches past the middle: the right half answers the left
				low[i] = yes(s.a/s.n > 0.5)
			} else {
				low[i] = yes(s.y/s.n > 0.5)
			}
		}
	} else {
		cols, down := k.cols, k.rows
		if k.m != nil {
			cols, down = k.m.Cols, k.m.Rows
		}
		for i := range a {
			a[i], y[i], _, _ = placeOf(k, i)
			if cols == 1 {
				a[i], y[i] = y[i], a[i]
			}
		}
		if cols == 1 {
			cols, down = down, cols
		}
		w.N = float64(cols)
		for i := range a {
			col[i] = float64(nearestCell(a[i], cols))
			if low[i] = yes(y[i] > 0.5); down <= 1 {
				low[i], y[i] = yes(a[i] > 0.5), math.Abs(2*a[i]-1)
			}
			p[i] = y[i]
		}
	}
	for _, f := range from {
		w.A, w.D = append(w.A, a[f]), append(w.D, math.Abs(2*a[f]-1))
		w.K, w.Low = append(w.K, col[f]), append(w.Low, low[f])
		if flip {
			w.Y, w.P = append(w.Y, 1-y[f]), append(w.P, 1-p[f])
		} else {
			w.Y, w.P = append(w.Y, y[f]), append(w.P, p[f])
		}
	}
	return w
}

// foldMap is a venue layout with one half taking the places of the other, across the middle.
func foldMap(m *config.Map, mirror string) *config.Map {
	out := *m
	out.XY = make([][2]float64, len(m.XY))
	fold := func(v float64, on bool) float64 {
		if on && v > 0.5 {
			return math.RoundToEven((1-v)*1e4) / 1e4
		}
		return v
	}
	for i, p := range m.XY {
		out.XY[i] = [2]float64{fold(p[0], mirror == "sides" || mirror == "both"), fold(p[1], mirror == "ends" || mirror == "both")}
	}
	return &out
}

// VenueMaps puts the whole venue on one grid, as XI Booking sends it: zone id -> a layout, for patterns that run across
// every area.
func VenueMaps(venue map[string]any, zones []config.Zone) map[string]*config.Map {
	out := map[string]*config.Map{}
	places, _ := venue["zones"].(map[string]any)
	for i := range zones {
		z := &zones[i]
		at, ok := places[z.ID].(map[string]any)
		if !ok {
			continue
		}
		both := maps.Clone(venue)
		maps.Copy(both, at)
		if m := config.ParseMap(both, z.Rows*z.Cols); m != nil {
			out[z.ID] = m
		}
	}
	return out
}
