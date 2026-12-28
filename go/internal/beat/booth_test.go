package beat

import (
	"net"
	"testing"
	"time"
)

// A player on a real (local) network: it only talks to devices that said they're there, and answers about its stick.
func TestJoinsTheBooth(t *testing.T) {
	udp := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	free := func() int { // a port nobody has
		c := udp()
		defer c.Close()
		return c.LocalAddr().(*net.UDPAddr).Port
	}
	port := func(c *net.UDPConn) int { return c.LocalAddr().(*net.UDPAddr).Port }
	start := time.Now()
	d := NewDecks(func() float64 { return time.Since(start).Seconds() })
	b := NewBooth(d)
	announce, update := udp(), udp()
	b.hear, b.tell = [2]int{free(), free()}, [2]int{port(announce), port(update)}
	b.near = func(net.IP) (pcAddress, bool) {
		return pcAddress{net.IPv4(127, 0, 0, 9).To4(), net.IPv4(127, 0, 0, 1).To4(), net.HardwareAddr{1, 2, 3, 4, 5, 6}}, true
	}
	b.Follow(true)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { b.Run(stop); close(done) }()
	defer func() { close(stop); <-done }()

	to := func(i int) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: b.hear[i]} }
	alive := func(n int) []byte {
		p := link(0x06, 0x36)
		copy(p[0x0c:0x20], make([]byte, 20))
		copy(p[0x0c:0x20], "CDJ-3000")
		p[0x24] = byte(n)
		return p
	}
	p := &player{n: 1, track: 5, bpm: 120, speed: 1, playing: true}
	joined := make(chan int, 100)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, _, err := announce.ReadFromUDP(buf)
			if err != nil {
				return
			}
			switch {
			case buf[0x0a] == 0x02 && buf[0x2e] == 7: // 7 is somebody else's
				no := link(0x08, 0x29)
				no[0x24] = 7
				announce.WriteToUDP(no, to(0))
			case buf[0x0a] == 0x06 && n == 0x36:
				joined <- int(buf[0x24])
				update.WriteToUDP(p.status(), to(1))
			}
		}
	}()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, _, err := update.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if buf[0x0a] != 0x05 || n != 0x30 || buf[0x2b] != 1 || buf[0x2f] != 3 {
				t.Errorf("asked %x", buf[:n])
			}
			a := link(0x06, 0xc0)
			a[0x27], a[0x2b], a[0x2d] = 1, 3, 'S'
			update.WriteToUDP(a, to(1))
		}
	}()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		announce.WriteToUDP(alive(1), to(0))
		if s, ok := d.Stick(Slot{1, 3}); ok {
			if n := <-joined; n != 8 || s.Name != "S" {
				t.Errorf("joined as %d, stick %+v", n, s)
			}
			return
		}
	}
	t.Fatal("never heard about the stick; ", b.Problem())
}

// Only players it's known to work with get a word from this PC, and none do while an XDJ-RX is about.
func TestStaysSilentForOtherPlayers(t *testing.T) {
	from := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	for _, c := range []struct {
		what  string
		names []string
		speak bool
	}{
		{"nobody", nil, false},
		{"a CDJ", []string{"CDJ-2000nexus"}, true},
		{"an XDJ-RX2", []string{"XDJ-RX2"}, false},
		{"an XDJ-RX2 before a CDJ", []string{"XDJ-RX2", "CDJ-3000"}, false},
		{"an XDJ-RX after a CDJ", []string{"CDJ-3000", "XDJ-RX"}, false},
		{"another player", []string{"XDJ-AZ"}, false},
	} {
		hears, err := net.ListenUDP("udp4", from)
		if err != nil {
			t.Fatal(err)
		}
		out, err := net.ListenUDP("udp4", from)
		if err != nil {
			t.Fatal(err)
		}
		b := NewBooth(NewDecks(func() float64 { return 0 }))
		port := hears.LocalAddr().(*net.UDPAddr).Port
		b.tell = [2]int{port, port}
		b.near = func(net.IP) (pcAddress, bool) {
			return pcAddress{net.IPv4(127, 0, 0, 9).To4(), net.IPv4(127, 0, 0, 1).To4(), net.HardwareAddr{1, 2, 3, 4, 5, 6}}, true
		}
		v := &visit{Booth: b, out: out, devices: map[int]device{}, refused: map[int]bool{}, asked: map[Slot]time.Time{}}
		now := time.Now()
		for i, name := range c.names {
			p := make([]byte, 0x36)
			copy(p, "Qspt1WmJOL")
			copy(p[0x0c:], name)
			p[0x0a], p[0x24] = 0x06, byte(i+1)
			v.take(heard{0, from, p})
			if i+1 == len(c.names) { // only what comes after everyone is there counts
				v.tick(now)
				v.tick(now.Add(5 * time.Second))
			}
		}
		if c.names == nil {
			v.tick(now)
		}
		hears.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		_, _, err = hears.ReadFromUDP(make([]byte, 100))
		if spoke := err == nil; spoke != c.speak {
			t.Errorf("%s: spoke %v", c.what, spoke)
		}
		if silent := b.Problem() != ""; silent == c.speak && c.names != nil {
			t.Errorf("%s: says %q", c.what, b.Problem())
		}
		hears.Close()
		out.Close()
	}
	// joined already when the XDJ-RX shows up: silent from its first packet, on either port
	v := &visit{Booth: NewBooth(NewDecks(func() float64 { return 0 })), number: 8, step: claimSteps}
	p := make([]byte, 0x36)
	copy(p, "Qspt1WmJOL")
	copy(p[0x0b:], "XDJ-RX2")
	v.take(heard{1, from, p})
	if v.number != 0 || !time.Now().Before(v.away) {
		t.Error("still there with an XDJ-RX")
	}
}
