package boxes

import (
	"slices"
	"testing"
	"time"
)

const (
	stageBox = "2.0.0.51"
	arrayBox = "2.0.0.200"
	console  = "2.0.0.77"
)

type clock struct{ t time.Time }

func (c *clock) wait(d time.Duration) { c.t = c.t.Add(d) }

func watcher() (*Watcher, *clock) {
	c := &clock{time.Date(2098, 1, 1, 22, 0, 0, 0, time.UTC)}
	w := New()
	w.now, w.started = func() time.Time { return c.t }, c.t
	w.own = []string{"2.0.0.10"}
	w.Watch([]string{stageBox, arrayBox})
	w.Stage(map[string][]int{stageBox: {0, 1}})
	return w, c
}

func dmx(port int) []byte {
	return append([]byte("Art-Net\x00"), 0, 0x50, 0, 14, 0, 0, byte(port), byte(port>>8), 0, 2, 255, 255)
}

// answer is an ArtPollReply. style 0 = a light box, 1 = a controller.
func answer(ip [4]byte, name string, style byte, merging bool, ports ...byte) []byte {
	p := make([]byte, 239)
	copy(p, "Art-Net\x00")
	p[9] = 0x21
	copy(p[10:], ip[:])
	copy(p[26:44], name)
	p[173] = byte(len(ports))
	for i, port := range ports {
		p[174+i], p[190+i] = 0x80, port
		if merging {
			p[182+i] = 0x88
		}
	}
	p[200] = style
	return p
}

func who(w *Watcher) string {
	out := ""
	for _, c := range w.Consoles() {
		out += "[" + c.IP + "|" + c.Name + "]"
	}
	return out
}

func expect(t *testing.T, w *Watcher, want string) {
	t.Helper()
	if got := who(w); got != want {
		t.Fatalf("consoles %q, want %q", got, want)
	}
}

func TestConsoleThatAsks(t *testing.T) {
	w, c := watcher()
	w.hear(pollPacket(), "2.0.0.10") // our own question comes back to us
	w.hear(pollPacket(), stageBox)
	w.hear(answer([4]byte{2, 0, 0, 51}, "eDMX4", 0, false, 0, 1), stageBox)
	w.hear(answer([4]byte{2, 0, 0, 60}, "new box", 0, false, 4), "2.0.0.60")
	expect(t, w, "")

	w.hear(pollPacket(), console)
	expect(t, w, "[2.0.0.77|]")
	if got := w.Consoles()[0].Boxes; !slices.Equal(got, []string{stageBox}) {
		t.Fatal("stopped for", got)
	}
	w.hear(answer([4]byte{2, 0, 0, 77}, "MagicQ", 1, false), console)
	for range 20 { // one that asks only every 10 s keeps the stage
		c.wait(10 * time.Second)
		w.hear(pollPacket(), console)
		expect(t, w, "[2.0.0.77|MagicQ]")
	}
	c.wait(24 * time.Second)
	expect(t, w, "[2.0.0.77|MagicQ]")
	c.wait(2 * time.Second)
	expect(t, w, "")
}

func TestConsoleThatSends(t *testing.T) {
	w, _ := watcher()
	w.hear(dmx(3<<4), stageBox) // a box's own input, not for the stage
	expect(t, w, "")
	w.hear(dmx(1), stageBox) // a console plugged into the box's input
	expect(t, w, "[2.0.0.51|]")
	w, _ = watcher()
	w.hear(dmx(9), console)
	expect(t, w, "[2.0.0.77|]")
	w.Stage(nil) // no stage, nothing to give up
	expect(t, w, "")
}

func TestConsoleOnlyTheBoxSees(t *testing.T) {
	w, c := watcher()
	mixing := answer([4]byte{2, 0, 0, 51}, "eDMX4", 0, true, 0, 1)
	quiet := answer([4]byte{2, 0, 0, 51}, "eDMX4", 0, false, 0, 1)
	w.hear(answer([4]byte{2, 0, 0, 200}, "16Port", 0, true, 0, 1), arrayBox)
	c.wait(5 * time.Second)
	w.hear(answer([4]byte{2, 0, 0, 200}, "16Port", 0, true, 0, 1), arrayBox)
	expect(t, w, "") // the array isn't the stage

	w.hear(mixing, stageBox)
	expect(t, w, "") // once can be a leftover
	c.wait(5 * time.Second)
	w.hear(mixing, stageBox)
	expect(t, w, "[|]")
	c.wait(time.Hour) // we stopped, so the box has nothing left to mix: that doesn't mean the console left
	w.hear(quiet, stageBox)
	expect(t, w, "[|]")

	w.TakeBack()
	expect(t, w, "")
	for range 5 { // still there after all: people said no, so no back and forth
		c.wait(5 * time.Second)
		w.hear(mixing, stageBox)
		expect(t, w, "")
	}
	c.wait(time.Minute)
	expect(t, w, "")
	w.hear(mixing, stageBox) // the next one counts again
	c.wait(5 * time.Second)
	w.hear(mixing, stageBox)
	expect(t, w, "[|]")
	w.hear(pollPacket(), console) // now it shows itself, so its leaving will be noticed
	expect(t, w, "[2.0.0.77|]")
	c.wait(time.Minute)
	expect(t, w, "")
}

func TestTakeBack(t *testing.T) {
	w, c := watcher()
	w.hear(pollPacket(), console)
	w.TakeBack()
	for range 5 {
		c.wait(3 * time.Second)
		w.hear(pollPacket(), console)
		expect(t, w, "")
	}
	c.wait(time.Minute)
	expect(t, w, "")
	w.hear(pollPacket(), console) // plugged in again
	expect(t, w, "[2.0.0.77|]")
}

func TestSettles(t *testing.T) {
	w, c := watcher()
	if w.Settled() {
		t.Fatal("too soon")
	}
	c.wait(4 * time.Second)
	if !w.Settled() {
		t.Fatal("never")
	}
}
