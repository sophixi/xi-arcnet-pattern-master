package engine

import (
	"math"
	"strings"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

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

func luma(r, g, b float32) float32 { return 0.299*r + 0.587*g + 0.114*b }

func amber(r, g float32) float32 { return min(r, g*2)/2 + min(r, g)/2 }

// encodePixels turns a zone's colours into channel values, a letter of the layout each. A D is a dimmer: it shares the
// brightness with the colours (splitDimmer).
func encodePixels(g *light, layout string, lut *curve, split bool) []uint8 {
	hasWhite := strings.Contains(layout, "W")
	split = split && strings.Count(layout, "D") == 1 && strings.ContainsAny(layout, "RGBWA")
	out := make([]uint8, 0, g.W*g.H*len(layout))
	for i := 0; i < len(g.Pix); i += 3 {
		r, gr, b := lut.at(g.Pix[i]), lut.at(g.Pix[i+1]), lut.at(g.Pix[i+2])
		dimmer := uint8(255)
		if split {
			var k float32
			dimmer, k = splitDimmer(max(r, gr, b))
			r, gr, b = r*k, gr*k, b*k
		}
		w, off := min(r, gr, b), float32(0)
		if hasWhite { // the white part comes from the white light
			off = w
		}
		for _, l := range []byte(layout) {
			v := float32(0)
			switch l {
			case 'L':
				v = luma(r, gr, b)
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
				out = append(out, dimmer)
				continue
			}
			out = append(out, channel(v))
		}
	}
	return out
}

var hazeValues = [4]uint8{0, 80, 160, 255}

// dimmers says which dimmer channels of a colour light share the brightness with the colours: the one for the whole
// light, or one for each section. Where a light has several for the same part nobody knows how they work together, so
// they stay at full and the colours do the dimming.
func dimmers(channels []config.Channel, secs int) (whole bool, section []bool) {
	count := make([]int, secs+1)
	for _, c := range channels {
		if c.Job == "dimmer" && c.Pixel <= secs {
			count[max(0, c.Pixel)]++
		}
	}
	section = make([]bool, secs)
	if count[0] > 0 {
		return count[0] == 1, section
	}
	for i := range section {
		section[i] = count[i+1] == 1
	}
	return false, section
}

// encodeJobs turns the colours of a zone from XI Booking into channel values, each channel by its job.
//
// Lights with sections take that many neighbouring pixels: a section's channel uses its own, a whole-light channel the
// light's average. Colour lights mix the colour (white taken out when there's a white channel) and share the brightness
// with a dimmer channel (split false: hold it at full); lights without colour put the brightness on the dimmer, or on
// white or UV when there's no dimmer.
func encodeJobs(g *light, channels []config.Channel, secs int, lut *curve, split bool, aims [][2]float64, beams []*config.Look, haze int, relay bool) []uint8 {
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
	whole, section := false, make([]bool, secs)
	if mix && split {
		whole, section = dimmers(channels, secs)
	}
	type part struct {
		r, g, b, w, lum float32
		dimmer          uint8
		k               float32 // what the dimmer leaves to the colours
	}
	parts := make([]part, secs)
	for l := range lights {
		all := part{dimmer: 255, k: 1}
		brightest := float32(0)
		for s := range parts {
			p := g.Pix[(l*secs+s)*3:]
			r, gr, b := lut.at(p[0]), lut.at(p[1]), lut.at(p[2])
			parts[s] = part{r, gr, b, min(r, gr, b), luma(r, gr, b), 255, 1}
			top := max(r, gr, b)
			brightest = max(brightest, top)
			if section[s] {
				parts[s].dimmer, parts[s].k = splitDimmer(top)
			}
			n := float32(secs)
			all.r, all.g, all.b = all.r+r/n, all.g+gr/n, all.b+b/n
			all.w, all.lum = all.w+parts[s].w/n, all.lum+parts[s].lum/n
		}
		if whole { // as bright as the brightest section needs
			all.dimmer, all.k = splitDimmer(brightest)
			for s := range parts {
				parts[s].k = all.k
			}
		}
		aim := config.DefaultAim
		if l < len(aims) {
			aim = aims[l]
		}
		pan := int(min(max(math.RoundToEven(aim[0]*65535), 0), 65535))
		tilt := int(min(max(math.RoundToEven(aim[1]*65535), 0), 65535))
		var beam *config.Look
		if l < len(beams) {
			beam = beams[l]
		}
		for _, c := range channels {
			p := &all
			if c.Pixel > 0 && c.Pixel <= secs {
				p = &parts[c.Pixel-1]
			}
			off := float32(0)
			if hasWhite {
				off = p.w
			}
			v := uint8(0)
			switch c.Job {
			case "red":
				v = channel((p.r - off) * p.k)
			case "green":
				v = channel((p.g - off) * p.k)
			case "blue":
				v = channel((p.b - off) * p.k)
			case "white", "uv":
				switch {
				case mix && c.Job == "white":
					v = channel(p.w * p.k)
				case mix:
				case hasDimmer:
					v = 255
				default:
					v = channel(p.lum)
				}
			case "amber":
				v = channel(amber(p.r, p.g) * p.k)
			case "lime":
			case "dimmer":
				if v = p.dimmer; !mix {
					v = channel(p.lum)
				}
			case "pan":
				v = uint8(pan >> 8)
			case "panFine":
				v = uint8(pan & 255)
			case "tilt":
				v = uint8(tilt >> 8)
			case "tiltFine":
				v = uint8(tilt & 255)
			case "haze", "fan":
				v = hazeValues[haze]
			case "relay":
				if relay {
					v = 255
				}
			default: // shutter (held open), move speed, anything else: the value XI Booking gave, unless the look sets it
				v = uint8(min(max(beamValue(&c, beam), 0), 255))
			}
			out = append(out, v)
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
