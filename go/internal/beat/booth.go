package beat

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	announcePort = 50000
	updatePort   = 50002
	boothName    = "XI lights"

	firstNumber = 7 // device numbers players don't use
	lastNumber  = 15

	packetEvery = 300 * time.Millisecond // while claiming a number
	aliveEvery  = 1500 * time.Millisecond
	askEvery    = 5 * time.Second // about the sticks
	askAgain    = time.Second     // about one that hasn't answered
	silentAfter = 10 * time.Second
	stayAway    = 10 * time.Minute // after a player that mustn't be talked to was last heard
)

// Joining is only for players it's known to work with. An XDJ-RX or RX2 doesn't take part in the DJ's network, and Beat
// Link's makers have reports of both crashing when a program joins it, so one of those keeps this PC silent, whatever
// else is there. Any other player that isn't on the list is left alone too.
var (
	joinFor  = []string{"CDJ-2000", "CDJ-3000", "CDJ-900", "XDJ-1000", "XDJ-XZ"}
	neverFor = []string{"XDJ-RX"}
)

func isOne(name string, of []string) bool {
	name = strings.ToUpper(strings.TrimSpace(name))
	return slices.ContainsFunc(of, func(start string) bool { return strings.HasPrefix(name, start) })
}

// nameIn is the device's name in a packet; the update port has it one place earlier.
func nameIn(p []byte, port int) string {
	at := 0x0c - port
	return printable(p[at : at+20])
}

func printable(b []byte) string {
	b, _, _ = bytes.Cut(b, []byte{0})
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, string(b)))
}

// Booth joins the DJ's network as a device of its own, which is what makes players say which track they have and where
// they are in it. It only listens: it never controls a player. It joins only while song light shows are on and a player
// it's known to work with is there; until then it doesn't send a thing.
type Booth struct {
	Decks *Decks

	on      atomic.Bool
	mu      sync.Mutex
	problem string

	// Other ports and another way to find the network, for tests.
	hear, tell [2]int // where it listens and sends: announcements, updates
	near       func(player net.IP) (pcAddress, bool)
}

// pcAddress is this PC on the DJ's network.
type pcAddress struct {
	ip, all net.IP // its address, and everyone's
	mac     net.HardwareAddr
}

// NewBooth is off until Follow.
func NewBooth(d *Decks) *Booth {
	ports := [2]int{announcePort, updatePort}
	return &Booth{Decks: d, hear: ports, tell: ports, near: nearest}
}

// Follow says whether anyone wants to know what's playing.
func (b *Booth) Follow(on bool) { b.on.Store(on) }

// Problem says why players can't be heard, "" when they can.
func (b *Booth) Problem() string { b.mu.Lock(); defer b.mu.Unlock(); return b.problem }

func (b *Booth) say(problem string) { b.mu.Lock(); b.problem = problem; b.mu.Unlock() }

// nearest is this PC's address on the same network as a player.
func nearest(player net.IP) (pcAddress, bool) {
	all, _ := net.Interfaces()
	for _, i := range all {
		if i.Flags&net.FlagUp == 0 || len(i.HardwareAddr) != 6 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || !n.Contains(player) {
				continue
			}
			ip, mask := n.IP.To4(), net.IP(n.Mask).To4()
			every := make(net.IP, 4)
			for k := range every {
				every[k] = ip[k] | ^mask[k]
			}
			return pcAddress{ip, every, i.HardwareAddr}, true
		}
	}
	return pcAddress{}, false
}

// Run listens until stop closes.
func (b *Booth) Run(stop <-chan struct{}) {
	for {
		if b.on.Load() {
			if err := b.follow(stop); err != nil {
				b.say(fmt.Sprintf("Can't ask the DJ's players what they play: %v", err))
			}
			b.Decks.Forget()
		} else {
			b.say("")
		}
		wait := time.Second
		if b.Problem() != "" {
			wait = retryAfter
		}
		select {
		case <-stop:
			return
		case <-time.After(wait):
		}
	}
}

type heard struct {
	port int // 0 announcements, 1 updates
	from *net.UDPAddr
	data []byte
}

type device struct {
	addr *net.UDPAddr
	name string
	seen time.Time
}

// visit is one time on the DJ's network.
type visit struct {
	*Booth
	out     *net.UDPConn
	devices map[int]device
	home    pcAddress
	number  int // ours, or the one being claimed; 0 = not there
	step    int // packets of the claim sent so far; claimed after the last
	refused map[int]bool
	next    time.Time
	away    time.Time // stay silent until then
	joined  time.Time // when the number was claimed
	strange time.Time // when something last came that isn't in the form players use
	asked   map[Slot]time.Time
}

func (b *Booth) follow(stop <-chan struct{}) error {
	var conns [2]*net.UDPConn
	in := make(chan heard, 64)
	quit := make(chan struct{})
	var readers sync.WaitGroup
	defer readers.Wait()
	defer close(quit)
	for i := range conns {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: b.hear[i]})
		if err != nil {
			return fmt.Errorf("another program (usually rekordbox) is holding port %d (%w)", b.hear[i], err)
		}
		defer c.Close()
		conns[i] = c
		readers.Go(func() {
			buf := make([]byte, 2048)
			for {
				n, from, err := c.ReadFromUDP(buf)
				if err != nil {
					select {
					case <-quit:
						return
					case <-time.After(50 * time.Millisecond): // Windows passes on that a device is gone: not the end
						continue
					}
				}
				select {
				case in <- heard{i, from, bytes.Clone(buf[:n])}:
				case <-quit:
					return
				}
			}
		})
	}
	b.say("")
	v := &visit{Booth: b, out: conns[1], devices: map[int]device{}, refused: map[int]bool{}, asked: map[Slot]time.Time{}}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for b.on.Load() {
		select {
		case <-stop:
			return nil
		case h := <-in:
			v.take(h)
		case now := <-tick.C:
			v.tick(now)
		}
	}
	return nil
}

func (v *visit) take(h heard) {
	b := h.data
	if h.from.IP.Equal(v.home.ip) {
		return
	}
	if len(b) < 0x25 || !bytes.HasPrefix(b, []byte("Qspt1WmJOL")) {
		v.strange = time.Now()
		return
	}
	name := nameIn(b, h.port)
	if isOne(name, neverFor) {
		v.away = time.Now().Add(stayAway)
		v.number, v.step = 0, 0
		return
	}
	if h.port == 1 {
		switch b[0x0a] {
		case 0x0a:
			v.Decks.Status(b)
		case 0x06:
			v.Decks.Media(b)
		}
		return
	}
	switch b[0x0a] {
	case 0x06: // I'm here
		v.devices[int(b[0x24])] = device{h.from, name, time.Now()}
		if int(b[0x24]) == v.number {
			v.leave(v.number)
		}
	case 0x08: // that number is taken
		if int(b[0x24]) == v.number {
			v.leave(v.number)
		}
	case 0x02: // someone wants a number
		if len(b) > 0x2e && int(b[0x2e]) == v.number {
			v.defend(h.from)
		}
	case 0x04:
		if int(b[0x24]) == v.number {
			v.defend(h.from)
		}
	}
}

// leave gives a number up. Another one is tried at the next tick.
func (v *visit) leave(taken int) {
	v.refused[taken] = true
	v.number, v.step = 0, 0
}

// defend says that our number is taken, once it's ours.
func (v *visit) defend(from *net.UDPAddr) {
	if v.step < claimSteps {
		return
	}
	p := v.packet(0x08, 0x29, 2)
	p[0x24] = byte(v.number)
	copy(p[0x25:], v.home.ip)
	v.send(p, from.IP, 0)
}

func (v *visit) tick(now time.Time) {
	if now.Before(v.away) {
		v.say("An XDJ-RX is on the DJ's network. It can't say which song it plays, so start songs by hand")
		return
	}
	var player net.IP
	var unknown string
	for n, d := range v.devices {
		if now.Sub(d.seen) > silentAfter {
			delete(v.devices, n)
		} else if isOne(d.name, joinFor) {
			player = d.addr.IP
		} else if n <= maxPlayers {
			unknown = d.name
		}
	}
	if player == nil {
		v.number, v.step = 0, 0
		clear(v.refused)
		if unknown != "" {
			v.say(fmt.Sprintf("This isn't known to work with the DJ's player (%s), so start songs by hand", unknown))
		} else if now.Sub(v.strange) < silentAfter {
			v.say("Something on the DJ's network talks in a way this can't read. Players encrypt it since a firmware update")
		} else {
			v.say("")
		}
		return
	}
	if v.number == 0 {
		h, ok := v.near(player)
		if !ok {
			v.say(fmt.Sprintf("The DJ's players are on another network than this PC (%v)", player))
			return
		}
		for n := firstNumber; n <= lastNumber && v.number == 0; n++ {
			if _, there := v.devices[n]; !there && !v.refused[n] {
				v.number = n
			}
		}
		if v.number == 0 {
			clear(v.refused)
			return
		}
		v.home, v.step, v.next = h, 0, now
		v.say("")
	}
	if !now.Before(v.next) {
		v.next = now.Add(packetEvery)
		if v.step < claimSteps {
			v.send(v.claim(), v.home.all, 0)
			v.step++
			v.joined = now
		} else {
			v.next = now.Add(aliveEvery)
			v.send(v.alive(), v.home.all, 0)
		}
	}
	if v.step == claimSteps {
		v.askSticks(now)
		v.say(v.unread(now))
	}
}

// unread says which player is there but doesn't tell this PC what it plays, "" when they all do.
func (v *visit) unread(now time.Time) string {
	if now.Sub(v.joined) < silentAfter {
		return v.Problem()
	}
	told := map[int]bool{}
	for _, p := range v.Decks.Players() {
		told[p.Deck] = true
	}
	for n := 1; n <= maxPlayers; n++ {
		if d, there := v.devices[n]; there && !told[n] && isOne(d.name, joinFor) {
			return fmt.Sprintf("Player %d (%s) is there but doesn't say what it plays. If its screen asks about an unencrypted connection, allow it", n, d.name)
		}
	}
	return ""
}

// askSticks asks players what stick each track came from.
func (v *visit) askSticks(now time.Time) {
	for _, s := range v.Decks.Slots() {
		every := askEvery
		if _, known := v.Decks.Stick(s); !known {
			every = askAgain
		}
		d, there := v.devices[s.Player]
		if !there || now.Sub(v.asked[s]) < every {
			continue
		}
		v.asked[s] = now
		p := v.packet(0x05, 0x30, 0)
		p[0x1f], p[0x21], p[0x23] = 1, byte(v.number), 0x0c
		copy(p[0x24:], v.home.ip)
		p[0x2b], p[0x2f] = byte(s.Player), byte(s.Slot)
		v.send(p, d.addr.IP, 1)
	}
}

// ---- the packets

const claimSteps = 12 // four kinds, three times each, as a player does when it's switched on

// packet has the start every packet shares. version 0 is for the ones on the update port, which have their name one
// place earlier.
func (v *visit) packet(kind byte, size int, version byte) []byte {
	p := make([]byte, size)
	copy(p, "Qspt1WmJOL")
	p[0x0a] = kind
	if version == 0 {
		copy(p[0x0b:0x1f], boothName)
		return p
	}
	copy(p[0x0c:0x20], boothName)
	p[0x20], p[0x21] = 1, version
	binary.BigEndian.PutUint16(p[0x22:], uint16(size))
	return p
}

// claim is the next packet of taking a number.
func (v *visit) claim() []byte {
	count := byte(v.step%3 + 1)
	switch v.step / 3 {
	case 0:
		p := v.packet(0x0a, 0x26, 4)
		p[0x24], p[0x25] = 1, 0x40
		return p
	case 1:
		p := v.packet(0x00, 0x2c, 3)
		p[0x24], p[0x25] = count, 1
		copy(p[0x26:], v.home.mac)
		return p
	case 2:
		p := v.packet(0x02, 0x32, 3)
		copy(p[0x24:], v.home.ip)
		copy(p[0x28:], v.home.mac)
		p[0x2e], p[0x2f], p[0x30], p[0x31] = byte(v.number), count, 1, 2
		return p
	}
	p := v.packet(0x04, 0x26, 3)
	p[0x24], p[0x25] = byte(v.number), count
	return p
}

// alive is said over and over; players send their reports to whoever says it.
func (v *visit) alive() []byte {
	p := v.packet(0x06, 0x36, 2)
	p[0x24], p[0x25] = byte(v.number), 1
	copy(p[0x26:], v.home.mac)
	copy(p[0x2c:], v.home.ip)
	p[0x30], p[0x34], p[0x35] = byte(len(v.devices)+1), 1, 0x64
	return p
}

func (v *visit) send(p []byte, to net.IP, port int) {
	v.out.WriteToUDP(p, &net.UDPAddr{IP: slices.Clone(to), Port: v.tell[port]})
}
