package boxes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

const (
	artNetPort = 6454
	everyone   = "2.255.255.255"
	Max        = 128 // boxes watched and reported
	pollEvery  = 10 * time.Second
	fresh      = 25 * time.Second          // a box that answered within this counts as answering
	portFresh  = 2*pollEvery + time.Second // and what it said about its outputs still holds
	scanFor    = 5 * time.Second           // how long Find boxes listens
	scanGap    = 1500 * time.Millisecond   // it asks three times: the network can drop one
	scanAsks   = 3
)

// Watcher asks every box "are you there?" and keeps what they say. When it can't listen, health is "unknown" and the
// lights carry on.
type Watcher struct {
	now  func() time.Time
	port int

	mu     sync.Mutex
	conn   *net.UDPConn
	ips    []string
	seen   map[string]said
	asked  map[string]time.Time // the first question a box hasn't answered
	outs   map[output]time.Time
	merges map[output]time.Time
	hears  func(reply, string) // Find boxes, while it runs
	deaf   string              // why it can't listen

	started  time.Time
	own      []string // this PC's addresses
	stage    map[string][]int
	visitors map[string]*visitor
	mixed    map[string]*mixing
}

type said struct {
	at   time.Time
	name string
}

type output struct {
	ip   string
	port int
}

// New sets it up; Run does the asking.
func New() *Watcher {
	return &Watcher{now: time.Now, started: time.Now(), port: artNetPort, seen: map[string]said{}, asked: map[string]time.Time{},
		outs: map[output]time.Time{}, merges: map[output]time.Time{},
		visitors: map[string]*visitor{}, mixed: map[string]*mixing{}}
}

// Watch says which boxes to ask.
func (w *Watcher) Watch(ips []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ips = ips
	maps.DeleteFunc(w.asked, func(ip string, _ time.Time) bool { return !slices.Contains(ips, ip) })
}

// Run asks and listens until stop closes.
func (w *Watcher) Run(stop <-chan struct{}) {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		if w.conn == nil {
			why := ""
			if err := w.listen(); err != nil {
				why = err.Error()
			}
			w.mu.Lock()
			w.deaf = why
			w.mu.Unlock()
		}
		w.poll()
		select {
		case <-stop:
			w.mu.Lock()
			if w.conn != nil {
				w.conn.Close()
			}
			w.mu.Unlock()
			return
		case <-tick.C:
		}
	}
}

// Problem says why the boxes can't be heard, "" when they can.
func (w *Watcher) Problem() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.deaf
}

// listen opens the Art-Net port, shared so another Art-Net program on this PC still works.
func (w *Watcher) listen() error {
	lc := net.ListenConfig{Control: shareAddress}
	pc, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf(":%d", w.port))
	if err != nil {
		return err
	}
	conn := pc.(*net.UDPConn)
	w.mu.Lock()
	w.conn = conn
	w.port = conn.LocalAddr().(*net.UDPAddr).Port
	w.mu.Unlock()
	go w.read(conn)
	return nil
}

func (w *Watcher) read(conn *net.UDPConn) {
	buf := make([]byte, 1024)
	for {
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		if n > 0 {
			w.hear(buf[:n], from.Addr().Unmap().String())
		}
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil { // Windows gives "nobody listens there" for an earlier question as an error here: carry on
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func (w *Watcher) hear(p []byte, sender string) {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := parseReply(p)
	if !ok {
		w.sign(p, nil, sender, now)
		return
	}
	w.sign(p, &r, sender, now)
	ip := sender
	if slices.Contains(w.ips, r.ip) {
		ip = r.ip
	}
	w.seen[ip] = said{now, r.name}
	delete(w.asked, ip)
	for _, p := range r.outputs {
		w.outs[output{ip, p}] = now
	}
	for _, p := range r.merging {
		w.merges[output{ip, p}] = now
	}
	w.mix(ip, r.merging, now)
	if w.hears != nil {
		w.hears(r, sender)
	}
}

func (w *Watcher) poll() {
	own := Addresses()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.conn == nil {
		return
	}
	w.own = append(own, "127.0.0.1")
	now := w.now()
	old := func(at time.Time) bool { return now.Sub(at) > portFresh }
	maps.DeleteFunc(w.outs, func(_ output, at time.Time) bool { return old(at) })
	maps.DeleteFunc(w.merges, func(_ output, at time.Time) bool { return old(at) })
	w.ask(w.conn, everyone) // a console that never asks answers this, so it's noticed too
	for _, ip := range w.ips {
		if w.ask(w.conn, ip) == nil {
			if _, ok := w.asked[ip]; !ok {
				w.asked[ip] = now
			}
		}
	}
}

func (w *Watcher) ask(conn *net.UDPConn, ip string) error {
	to, err := netip.ParseAddr(ip)
	if err == nil {
		_, err = conn.WriteToUDPAddrPort(pollPacket(), netip.AddrPortFrom(to, uint16(w.port)))
	}
	return err
}

// Health is "answering", "not answering" or "unknown".
func (w *Watcher) Health(ip string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.health(ip)
}

func (w *Watcher) health(ip string) string {
	if w.conn == nil {
		return "unknown"
	}
	now := w.now()
	if s, ok := w.seen[ip]; ok && now.Sub(s.at) <= fresh {
		return "answering"
	}
	if at, ok := w.asked[ip]; ok && now.Sub(at) >= fresh-pollEvery {
		return "not answering"
	}
	return "unknown"
}

// Report is what XI Booking shows for a box. From is this PC's address that reaches it ("" = no way there), which shows
// a cable in the wrong network port.
type Report struct {
	IP      string   `json:"ip"`
	From    string   `json:"from"`
	Health  string   `json:"health"`
	Name    string   `json:"name"`
	Outputs []string `json:"outputs"`
	Merging []string `json:"merging"`
}

// Report says all there is to say about one box.
func (w *Watcher) Report(ip string) Report {
	from := AddressTo(ip)
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	ports := func(m map[output]time.Time) []string {
		var got []int
		for o, at := range m {
			if o.ip == ip && now.Sub(at) <= portFresh {
				got = append(got, o.port)
			}
		}
		return portNames(got)
	}
	return Report{ip, from, w.health(ip), w.seen[ip].name, ports(w.outs), ports(w.merges)}
}

func portNames(ports []int) []string {
	slices.Sort(ports)
	out := []string{}
	for _, p := range slices.Compact(ports) {
		out = append(out, config.PortName(p))
	}
	return out
}

// ---- Find boxes: ask the whole network, not only the boxes the lights already use

// Scan is what a search found. OnNetwork nil = this PC's addresses couldn't be read.
type Scan struct {
	ID        string  `json:"id"`
	Error     string  `json:"error"`
	OnNetwork *bool   `json:"onNetwork"`
	Boxes     []Found `json:"boxes"`
	At        string  `json:"at"`
}

// Found is one box. Shared = two boxes answered from the same address.
type Found struct {
	IP       string   `json:"ip"`
	Name     string   `json:"name"`
	LongName string   `json:"longName"`
	RDM      bool     `json:"rdm"`
	Outputs  []string `json:"outputs"`
	Shared   bool     `json:"shared"`
}

// Find searches the lighting network. It takes a few seconds.
func (w *Watcher) Find(id string, addresses []string) Scan {
	out := Scan{ID: id, Boxes: []Found{}}
	if len(addresses) > 0 {
		out.OnNetwork = new(slices.ContainsFunc(addresses, func(a string) bool { return netip.MustParseAddr(a).As4()[0] == 2 }))
	}
	type box struct {
		reply
		macs map[string]bool
	}
	found := map[string]*box{}
	hears := func(r reply, sender string) {
		if r.ip == "0.0.0.0" {
			r.ip = sender
		}
		if !r.node || slices.Contains(addresses, r.ip) {
			return
		}
		b := found[r.ip]
		if b == nil {
			b = &box{r, map[string]bool{}}
			found[r.ip] = b
		} else {
			b.outputs = append(b.outputs, r.outputs...)
			b.rdm = b.rdm || r.rdm
		}
		if r.mac != "" {
			b.macs[r.mac] = true
		}
	}
	w.mu.Lock()
	conn, ips := w.conn, slices.Clone(w.ips)
	if conn == nil || w.hears != nil {
		w.mu.Unlock()
		out.Error = "port 6454 is in use by another program on the lighting PC"
		return out
	}
	w.hears = hears
	w.mu.Unlock()

	// 255.255.255.255 from each of this PC's addresses also reaches a box still on its factory address: Windows would
	// otherwise send it out of one network port only. A few boxes answer the port that asked instead of 6454.
	var own []*net.UDPConn
	for _, a := range addresses {
		if c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(a)}); err == nil {
			own = append(own, c)
			go w.read(c)
		}
	}
	sent := false
	start := time.Now()
	for range scanAsks {
		for _, ip := range append([]string{everyone, "255.255.255.255"}, ips...) {
			sent = w.ask(conn, ip) == nil || sent
		}
		for _, c := range own {
			sent = w.ask(c, "255.255.255.255") == nil || sent
		}
		time.Sleep(scanGap)
	}
	time.Sleep(scanFor - time.Since(start))
	for _, c := range own {
		c.Close()
	}
	w.mu.Lock()
	w.hears = nil
	w.mu.Unlock()
	if !sent {
		out.Error = "the lighting PC couldn't send on any network port"
	}
	for ip, b := range found {
		names := portNames(b.outputs)
		out.Boxes = append(out.Boxes, Found{ip, b.name, b.longName, b.rdm, names[:min(len(names), Max)], len(b.macs) > 1})
	}
	slices.SortFunc(out.Boxes, func(a, b Found) int {
		x, _ := netip.ParseAddr(a.IP)
		y, _ := netip.ParseAddr(b.IP)
		return cmp.Or(x.Compare(y), cmp.Compare(a.IP, b.IP))
	})
	out.Boxes = out.Boxes[:min(len(out.Boxes), Max)]
	return out
}

// AddressTo is this PC's own address that reaches ip, "" = no way there. Nothing is sent.
func AddressTo(ip string) string {
	c, err := net.Dial("udp4", net.JoinHostPort(ip, fmt.Sprint(artNetPort)))
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// Addresses are this PC's own, the one towards the lights first.
func Addresses() []string {
	var out []string
	add := func(ip netip.Addr) {
		if s := ip.String(); ip.Is4() && !ip.IsLoopback() && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if a, err := netip.ParseAddr(AddressTo("2.0.0.200")); err == nil {
		add(a)
	}
	all, _ := net.InterfaceAddrs()
	for _, a := range all {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				add(ip.Unmap())
			}
		}
	}
	return out
}
