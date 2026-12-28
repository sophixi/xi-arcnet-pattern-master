package engine

import (
	"net"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

// What a box hears, byte by byte.
func TestArtNetPacket(t *testing.T) {
	box, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: artNetPort})
	if err != nil {
		t.Skip("the Art-Net port is taken here: ", err)
	}
	defer box.Close()
	a := NewArtNet("")
	a.Send("127.0.0.1", 0x1234, []byte{9, 8, 7})
	a.End()
	box.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 600)
	n, _, err := box.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	got := buf[:n]
	seq := got[12]
	want := "Art-Net\x00" + "\x00\x50" + "\x00\x0e" + string(seq) + "\x00" + "\x34\x12" + "\x00\x04" + "\x09\x08\x07\x00"
	if string(got) != want || seq == 0 {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestVideoPlaysAndLoops(t *testing.T) {
	if _, err := findFFmpeg(); err != nil {
		t.Skip(err)
	}
	e := bigVenue(t, 0)
	dir := t.TempDir()
	e.Cfg.MediaFolder = dir
	// a quarter of a second of red, then a quarter of green
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=red:s=64x32:r=24:d=0.25", "-f", "lavfi", "-i", "color=lime:s=64x32:r=24:d=0.25",
		"-filter_complex", "concat=n=2", "-c:v", "mpeg4", "-q:v", "2", filepath.Join(dir, "clip.mp4")).CombinedOutput(); err != nil {
		t.Skipf("can't make a clip here: %s", out)
	}
	z := &e.Cfg.Zones[0]
	z.Layout = "RGB"
	e.SetLook(z, config.ParseLook(map[string]any{"mode": "media", "media": "clip.mp4"}), 0, nil)
	defer e.Close()
	seen := ""
	for end := time.Now().Add(8 * time.Second); len(seen) < 5 && time.Now().Before(end); time.Sleep(4 * time.Millisecond) {
		e.Tick(1.0 / 60)
		p := e.ZoneGrid(z.ID).Pix
		now := byte('-')
		switch {
		case p[0] > 200 && p[1] < 60:
			now = 'r'
		case p[1] > 200 && p[0] < 60:
			now = 'g'
		}
		if now != '-' && (seen == "" || seen[len(seen)-1] != now) {
			seen += string(now)
		}
	}
	if seen != "rgrgr" {
		t.Errorf("saw %q %s", seen, e.Problem())
	}
}
