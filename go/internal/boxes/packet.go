// Package boxes keeps track of the Art-Net boxes: which ones answer, what their outputs are set to, whether a second
// program is sending to them, and which are on the network that nobody has added yet.
package boxes

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"strings"
)

const (
	opPoll      = 0x2000
	opPollReply = 0x2100
	opDMX       = 0x5000
)

func pollPacket() []byte {
	return append([]byte("Art-Net\x00"), opPoll&0xFF, opPoll>>8, 0, 14, 0, 0)
}

// reply is what a box says about itself.
type reply struct {
	ip             string
	name, longName string
	outputs        []int // the universes its DMX outputs are set to
	merging        []int // and the ones it's mixing from two senders
	rdm            bool
	mac            string
	node           bool // a light box, not another lighting program answering
}

func words(b []byte) string {
	b, _, _ = bytes.Cut(b, []byte{0})
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r > 126 {
			return '\uFFFD'
		}
		return r
	}, string(b)))
}

// parseReply reads an ArtPollReply; a box with many outputs sends one for every four.
func parseReply(p []byte) (r reply, ok bool) {
	if len(p) < 44 || !bytes.HasPrefix(p, []byte("Art-Net\x00")) || binary.LittleEndian.Uint16(p[8:]) != opPollReply {
		return r, false
	}
	r.ip = netip.AddrFrom4([4]byte(p[10:14])).String()
	r.name = words(p[26:44])
	r.longName = words(p[44:min(len(p), 108)])
	r.rdm = p[23]&0x02 != 0
	if len(p) >= 194 {
		n := int(p[173])
		if n == 0 {
			n = 4
		}
		for i := range min(4, n) {
			if p[174+i]&0x80 == 0 {
				continue
			}
			port := int(p[18]&0x7F)<<8 | int(p[19]&0x0F)<<4 | int(p[190+i]&0x0F)
			r.outputs = append(r.outputs, port)
			if p[182+i]&0x08 != 0 {
				r.merging = append(r.merging, port)
			}
		}
	}
	if len(p) >= 207 && !bytes.Equal(p[201:207], make([]byte, 6)) {
		r.mac = hex.EncodeToString(p[201:207])
	}
	r.node = len(p) <= 200 || p[200] == 0 || len(r.outputs) > 0
	return r, true
}
