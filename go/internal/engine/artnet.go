package engine

import (
	"encoding/binary"
	"net"
	"net/netip"
	"time"
)

const artNetPort = 6454

// Sender puts one universe on the network. End closes the frame.
type Sender interface {
	Send(ip string, port int, data []byte)
	End()
}

// ArtNet sends DMX to the light boxes.
type ArtNet struct {
	bind    string
	conn    *net.UDPConn
	retryAt time.Time
	seq     byte
	pkt     []byte
	Errors  map[string]string // box -> why the last send to it failed
}

// NewArtNet sends from this PC's address `bind` ("" = whichever the system picks).
func NewArtNet(bind string) *ArtNet {
	return &ArtNet{bind: bind, seq: 1, Errors: map[string]string{}}
}

// Bind changes the address it sends from.
func (a *ArtNet) Bind(ip string) {
	if ip == a.bind {
		return
	}
	if a.conn != nil {
		a.conn.Close()
	}
	a.bind, a.conn, a.retryAt = ip, nil, time.Time{}
}

func (a *ArtNet) open() error {
	if a.conn != nil && time.Now().Before(a.retryAt) {
		return nil
	}
	if a.conn != nil && a.retryAt.IsZero() {
		return nil
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(a.bind)})
	a.retryAt = time.Time{}
	if err != nil { // the lighting port isn't up yet (the PC just started, cable out): send anyway, try again soon
		a.retryAt = time.Now().Add(5 * time.Second)
		if a.conn != nil {
			return nil
		}
		conn, err = net.ListenUDP("udp4", nil)
	}
	if err != nil {
		return err
	}
	if a.conn != nil {
		a.conn.Close()
	}
	a.conn = conn
	return nil
}

func (a *ArtNet) Send(ip string, port int, data []byte) {
	n := max(2, len(data)+len(data)%2) // Art-Net wants an even length
	a.pkt = append(a.pkt[:0], "Art-Net\x00\x00\x50\x00\x0e"...)
	a.pkt = append(a.pkt, a.seq, 0, byte(port), byte(port>>8)&0x7F)
	a.pkt = binary.BigEndian.AppendUint16(a.pkt, uint16(n))
	a.pkt = append(a.pkt, data...)
	for len(a.pkt) < 18+n {
		a.pkt = append(a.pkt, 0)
	}
	to, err := netip.ParseAddr(ip)
	if err == nil {
		err = a.open()
	}
	if err == nil {
		_, err = a.conn.WriteToUDPAddrPort(a.pkt, netip.AddrPortFrom(to, artNetPort))
	}
	if err != nil {
		a.Errors[ip] = err.Error()
	} else {
		delete(a.Errors, ip)
	}
}

func (a *ArtNet) End() { a.seq = a.seq%255 + 1 }
