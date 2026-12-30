package engine

import (
	"math"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

func jobs(names ...string) (out []config.Channel) {
	for _, n := range names {
		out = append(out, config.Channel{Job: n, Value: 200})
	}
	return out
}

func encode(l *light, channels []config.Channel, secs int) []uint8 {
	return encodeJobs(l, channels, secs, newCurve(2.2), true, nil, nil, 0, false)
}

// The dimmer and the colours together give the light the curve asks for, all the way down, without jumping about.
func TestDimmerSharesTheBrightness(t *testing.T) {
	seen := map[[4]uint8]bool{}
	var last [4]uint8
	for step := 1; step <= 1000; step++ {
		level := float64(step) / 1000
		g := newLight(1, 1)
		copy(g.Pix, []float32{255, 128, 40})
		dim(g, level)
		got := [4]uint8(encode(g, jobs("dimmer", "red", "green", "blue"), 1))
		if got[0] < last[0] || int(got[1]) < int(last[1])-2 { // the colours make up for the dimmer's rounding
			t.Fatalf("at %v: %v after %v", level, got, last)
		}
		last = got
		if level <= 0.2 {
			seen[got] = true
		}
		for k, c := range []float64{255, 128, 40} {
			want := math.Pow(c/255*level, 2.2)
			is := float64(got[0]) / 255 * float64(got[k+1]) / 255
			if math.Abs(is-want) > 0.5/255*float64(got[0])/255+1e-4 {
				t.Fatalf("at %v: colour %d gives %v, want %v (%v)", level, k, is, want, got)
			}
		}
	}
	if last != [4]uint8{255, 255, 56, 4} {
		t.Error("full:", last)
	}
	t.Log("different steps below 20%:", len(seen))
	if len(seen) < 60 { // it was 8
		t.Error("too few steps below 20%:", len(seen))
	}
	if got := encode(newLight(1, 1), jobs("dimmer", "red"), 1); !slices.Equal(got, []uint8{0, 0}) {
		t.Error("dark:", got)
	}
}

func TestDimmersOfSections(t *testing.T) {
	two := newLight(2, 1)
	copy(two.Pix, []float32{255, 0, 0, 0, 0, 51}) // section 1 full red, section 2 blue at 20%
	at := func(job string, pixel int) config.Channel { return config.Channel{Job: job, Pixel: pixel, Value: 200} }
	low := math.Pow(0.2, 2.2)
	for _, c := range []struct {
		what     string
		channels []config.Channel
		want     []uint8
	}{
		{"one dimmer for the light follows its brightest section", []config.Channel{at("dimmer", 0), at("red", 1), at("blue", 2)}, []uint8{255, 255, channel(float32(low))}},
		{"a dimmer for each section", []config.Channel{at("dimmer", 1), at("red", 1), at("dimmer", 2), at("blue", 2)}, []uint8{255, 255, 44, uint8(math.Round(low * 255 / 44 * 255))}},
		{"section dimmers under a master stay at full", []config.Channel{at("dimmer", 0), at("dimmer", 2), at("blue", 2)}, []uint8{255, 255, channel(float32(low))}},
		{"two dimmers for one thing stay at full", []config.Channel{at("dimmer", 0), at("dimmer", 0), at("blue", 2)}, []uint8{255, 255, channel(float32(low))}},
		{"strobe and speed keep their value", []config.Channel{at("dimmer", 0), at("red", 0), at("shutter", 0), at("speed", 0)}, []uint8{255, 128, 200, 200}},
	} {
		if got := encode(two, c.channels, 2); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
	white := newLight(1, 1)
	fill(white.Pix, 51)
	if got := encode(white, jobs("dimmer", "white"), 1); !slices.Equal(got, []uint8{7, 255}) {
		t.Error("a light without colour dims on its dimmer:", got)
	}
	if got := encodePixels(white, "DRGBW", newCurve(2.2), true); !slices.Equal(got, []uint8{44, 0, 0, 0, 43}) {
		t.Error("a zone made by hand:", got)
	}
}

// After a frame every box on the lighting network is told once to put it out, only when it's switched on.
func TestArtSync(t *testing.T) {
	if to, ok := everyoneNear(netip.AddrFrom4([4]byte{2, 0, 0, 51})); !ok || to.String() != "2.255.255.255" {
		t.Error(to, ok)
	}
	if _, ok := everyoneNear(netip.AddrFrom4([4]byte{192, 168, 1, 5})); ok {
		t.Error("the size of an ordinary network isn't known")
	}
	box, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: artNetPort})
	if err != nil {
		t.Skip("the Art-Net port is taken here: ", err)
	}
	defer box.Close()
	a := NewArtNet("")
	hear := func() string {
		box.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		buf := make([]byte, 600)
		n, _, _ := box.ReadFromUDP(buf)
		return string(buf[:n])
	}
	a.Sync = true
	a.Send("127.0.0.1", 1, []byte{1, 2})
	hear()
	a.End()
	if got := hear(); got != "" {
		t.Errorf("a box outside Art-Net's networks heard %q", got)
	}
	a.ask[netip.AddrFrom4([4]byte{127, 0, 0, 1})] = true
	a.End()
	if got := hear(); got != "Art-Net\x00\x00\x52\x00\x0e\x00\x00" {
		t.Errorf("sync %q", got)
	}
	a.End()
	if got := hear(); got != "" {
		t.Errorf("nothing was sent, but %q", got)
	}
}
