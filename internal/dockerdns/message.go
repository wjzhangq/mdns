package dockerdns

import (
	"encoding/binary"
	"errors"
	"net"
	"strings"

	"github.com/wjzhangq/mdns/internal/mdns"
)

const (
	headerLen = 12
	maxUDP    = 512
	// answerTTL is short because containers cache unicast answers and get no
	// mDNS goodbye or cache-flush when a host moves.
	answerTTL = 10

	rcodeSuccess  = 0
	rcodeFormErr  = 1
	rcodeServFail = 2
	rcodeNXDomain = 3
	rcodeNotImp   = 4
	rcodeRefused  = 5
)

type question struct {
	name  string // lower case, no trailing dot
	typ   uint16
	class uint16
	end   int // offset just past the question
}

// parseQuestion reads the single question of a query. Replies copy the question
// bytes verbatim, so the client's name casing survives.
func parseQuestion(msg []byte) (question, error) {
	if len(msg) < headerLen || binary.BigEndian.Uint16(msg[4:]) != 1 {
		return question{}, errors.New("expected exactly one question")
	}
	var labels []string
	off := headerLen
	for {
		if off >= len(msg) {
			return question{}, errors.New("truncated name")
		}
		l := int(msg[off])
		off++
		if l == 0 {
			break
		}
		if l > 63 || off+l > len(msg) || off+l-headerLen > 254 {
			return question{}, errors.New("bad label")
		}
		labels = append(labels, string(msg[off:off+l]))
		off += l
	}
	if off+4 > len(msg) {
		return question{}, errors.New("truncated question")
	}
	return question{
		name:  strings.ToLower(strings.Join(labels, ".")),
		typ:   binary.BigEndian.Uint16(msg[off:]),
		class: binary.BigEndian.Uint16(msg[off+2:]),
		end:   off + 4,
	}, nil
}

// localHost strips .local from name. ok is true for every name in the .local
// domain, including "local" itself, none of which may leak to upstream DNS.
func localHost(name string) (host string, ok bool) {
	if name == "local" {
		return "", true
	}
	return strings.CutSuffix(name, ".local")
}

func buildReply(query []byte, q question, rcode byte, ips []net.IP, tcp bool) []byte {
	out := append(make([]byte, 0, maxUDP), query[:q.end]...)
	setReplyHeader(out, rcode)
	out[2] |= 0x04 // authoritative
	if q.class != mdns.ClassIN || (q.typ != mdns.TypeA && q.typ != mdns.TypeANY) {
		return out
	}
	count := uint16(0)
	for _, ip := range ips {
		v4 := ip.To4()
		if v4 == nil {
			continue
		}
		if !tcp && len(out)+16 > maxUDP {
			out[2] |= 0x02 // truncated: the client retries over TCP
			break
		}
		out = append(out, 0xc0, headerLen)
		out = binary.BigEndian.AppendUint16(out, mdns.TypeA)
		out = binary.BigEndian.AppendUint16(out, mdns.ClassIN)
		out = binary.BigEndian.AppendUint32(out, answerTTL)
		out = binary.BigEndian.AppendUint16(out, 4)
		out = append(out, v4...)
		count++
	}
	binary.BigEndian.PutUint16(out[6:], count)
	return out
}

// errorReply answers query with rcode, echoing the question when it parses.
func errorReply(query []byte, rcode byte) []byte {
	end := headerLen
	q, err := parseQuestion(query)
	if err == nil {
		end = q.end
	}
	out := append([]byte(nil), query[:end]...)
	setReplyHeader(out, rcode)
	if err != nil {
		binary.BigEndian.PutUint16(out[4:], 0)
	}
	return out
}

// setReplyHeader turns a copied query header into a reply header, keeping the
// ID, opcode, RD bit and question count.
func setReplyHeader(msg []byte, rcode byte) {
	msg[2] = msg[2]&0x79 | 0x80
	msg[3] = 0x80 | rcode // recursion available
	clear(msg[6:headerLen])
}
