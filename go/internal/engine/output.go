package engine

import (
	"math"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/img"
)

// gammaTable is the bulbs' output curve: 0 stays 0, 255 stays 255.
func gammaTable(gamma float64) (t [256]uint8) {
	for i := range t {
		t[i] = uint8(min(math.Pow(float64(i)/255, gamma)*255+0.5, 255))
	}
	return t
}

// lookTable is contrast around mid-grey, then brightness: 0 = black, 0.5 = unchanged, 1 = white.
func lookTable(contrast, brightness float64) (t [256]uint8) {
	for i := range t {
		x := min(max((float64(i)-127.5)*contrast+127.5, 0), 255)
		if brightness <= 0.5 {
			x *= brightness / 0.5
		} else {
			x += (255 - x) * (brightness - 0.5) / 0.5
		}
		t[i] = uint8(math.RoundToEven(x))
	}
	return t
}

func dimmed(v uint8, level float64) uint8 { return uint8(float32(v) * float32(level)) }

func dim(g *img.Image, level float64) {
	if level >= 1 {
		return
	}
	var t [256]uint8
	for i := range t {
		t[i] = dimmed(uint8(i), level)
	}
	for i, v := range g.Pix {
		g.Pix[i] = t[v]
	}
}

func amber(r, g int) int { return min(r, g*2)/2 + min(r, g)/2 }

// encodePixels turns a zone's colours into channel values, a letter of the layout each.
func encodePixels(g *img.Image, layout string, lut *[256]uint8) []uint8 {
	hasWhite := false
	for _, l := range layout {
		hasWhite = hasWhite || l == 'W'
	}
	out := make([]uint8, 0, g.W*g.H*len(layout))
	for i := 0; i < len(g.Pix); i += 3 {
		r8, g8, b8 := lut[g.Pix[i]], lut[g.Pix[i+1]], lut[g.Pix[i+2]]
		r, gr, b := int(r8), int(g8), int(b8)
		w, off := min(r, gr, b), 0
		if hasWhite { // the white part comes from the white light
			off = w
		}
		for _, l := range []byte(layout) {
			v := 0
			switch l {
			case 'L':
				v = int(img.Luma(r8, g8, b8))
			case 'R':
				v = r - off
			case 'G':
				v = gr - off
			case 'B':
				v = b - off
			case 'W':
				v = w
			case 'A':
				v = amber(r, gr)
			case 'D':
				v = 255
			}
			out = append(out, uint8(v))
		}
	}
	return out
}

var hazeValues = [4]uint8{0, 80, 160, 255}

// encodeJobs turns the colours of a zone from XI Booking into channel values, each channel by its job.
//
// Lights with sections take that many neighbouring pixels: a section's channel uses its own, a whole-light channel the
// light's average. Colour lights mix the colour (white taken out when there's a white channel) and hold any dimmer at
// full; lights without colour put the brightness on the dimmer, or on white or UV when there's no dimmer.
func encodeJobs(g *img.Image, channels []config.Channel, secs int, lut *[256]uint8, aims [][2]float64, haze int, relay bool) []uint8 {
	lights := max(1, g.W/secs)
	out := make([]uint8, 0, lights*len(channels))
	if lights*secs > g.W {
		return make([]uint8, lights*len(channels))
	}
	mix, hasWhite, hasDimmer := false, false, false
	for _, c := range channels {
		switch c.Job {
		case "red", "green", "blue", "amber", "lime":
			mix = true
		case "white":
			hasWhite = true
		case "dimmer":
			hasDimmer = true
		}
	}
	type part struct{ r, g, b, w, lum int }
	parts := make([]part, secs)
	for l := range lights {
		var sum part
		for s := range parts {
			p := g.Pix[(l*secs+s)*3:]
			r, gr, b := lut[p[0]], lut[p[1]], lut[p[2]]
			parts[s] = part{int(r), int(gr), int(b), int(min(r, gr, b)), int(img.Luma(r, gr, b))}
			sum.r, sum.g, sum.b = sum.r+int(r), sum.g+int(gr), sum.b+int(b)
			sum.w, sum.lum = sum.w+parts[s].w, sum.lum+parts[s].lum
		}
		avg := func(n int) int { return int(math.RoundToEven(float64(n) / float64(secs))) }
		all := part{avg(sum.r), avg(sum.g), avg(sum.b), avg(sum.w), avg(sum.lum)}
		aim := config.DefaultAim
		if l < len(aims) {
			aim = aims[l]
		}
		pan := int(min(max(math.RoundToEven(aim[0]*65535), 0), 65535))
		tilt := int(min(max(math.RoundToEven(aim[1]*65535), 0), 65535))
		for _, c := range channels {
			p := all
			if c.Pixel > 0 && c.Pixel <= secs {
				p = parts[c.Pixel-1]
			}
			off := 0
			if hasWhite {
				off = p.w
			}
			v := 0
			switch c.Job {
			case "red":
				v = p.r - off
			case "green":
				v = p.g - off
			case "blue":
				v = p.b - off
			case "white", "uv":
				switch {
				case mix && c.Job == "white":
					v = p.w
				case mix:
				case hasDimmer:
					v = 255
				default:
					v = p.lum
				}
			case "amber":
				v = amber(p.r, p.g)
			case "lime":
			case "dimmer":
				if v = p.lum; mix {
					v = 255
				}
			case "pan":
				v = pan >> 8
			case "panFine":
				v = pan & 255
			case "tilt":
				v = tilt >> 8
			case "tiltFine":
				v = tilt & 255
			case "haze", "fan":
				v = int(hazeValues[haze])
			case "relay":
				if relay {
					v = 255
				}
			default: // shutter (held open), move speed, anything else: the value XI Booking gave
				v = c.Value
			}
			out = append(out, uint8(min(max(v, 0), 255)))
		}
	}
	return out
}

// place is a universe on a box.
type place struct {
	ip   string
	port int
}

// patch writes a zone's channel values where they go: write(universe, first channel from 0, values).
func patch(z *config.Zone, enc []uint8, rows, cols int, write func(port, start int, data []uint8)) {
	n := len(z.Layout)
	pixel := func(r, c int) []uint8 {
		if z.Serpentine && r%2 == 1 {
			c = cols - 1 - c
		}
		if z.FlipX {
			c = cols - 1 - c
		}
		if z.FlipY {
			r = rows - 1 - r
		}
		at := (r*cols + c) * n
		return enc[at : at+n]
	}
	port, ch := z.Port(), z.StartChannel-1
	for r := range rows {
		if z.RowPerUniverse {
			port, ch = z.Port()+r, z.StartChannel-1
		}
		for c := range cols {
			if ch+n > 512 { // a pixel is never split over two universes
				port, ch = port+1, 0
			}
			write(port, ch, pixel(r, c))
			ch += n
		}
	}
}

// Universes is every universe a zone writes to.
func Universes(z *config.Zone) []int {
	n, port, ch := len(z.Layout), z.Port(), z.StartChannel-1
	var out []int
	if z.RowPerUniverse {
		for r := range z.Rows {
			out = append(out, port+r)
		}
		return out
	}
	out = append(out, port)
	total := z.Rows * z.Cols
	if len(z.Channels) > 0 {
		total = z.Lights()
	}
	for range total {
		if ch+n > 512 {
			port, ch = port+1, 0
			out = append(out, port)
		}
		ch += n
	}
	return out
}
