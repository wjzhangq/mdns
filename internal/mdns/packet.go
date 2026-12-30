package mdns

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
)

const (
	TypeA    uint16 = 1
	TypePTR  uint16 = 12
	TypeTXT  uint16 = 16
	TypeAAAA uint16 = 28
	TypeSRV  uint16 = 33
	TypeNSEC uint16 = 47
	TypeANY  uint16 = 255

	ClassIN    uint16 = 1
	classFlush uint16 = 0x8000

	flagResponse uint16 = 0x8000
	flagAA       uint16 = 0x0400
)

// ServiceType is the DNS-SD service type used to browse registered nodes.
const ServiceType = "_mdnsreg._udp.local"

type Question struct {
	Name  string
	Type  uint16
	Class uint16
}

type Record struct {
	Name  string
	Type  uint16
	Class uint16
	TTL   uint32
	Data  []byte
}

type Message struct {
	ID        uint16
	Flags     uint16
	Questions []Question
	Answers   []Record
}

func cleanName(n string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(n), "."))
}

func encodeName(name string) ([]byte, error) {
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return []byte{0}, nil
	}
	var out []byte
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 {
			return nil, fmt.Errorf("invalid label %q in %q", label, name)
		}
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	return append(out, 0), nil
}

func decodeName(msg []byte, off int) (string, int, error) {
	var labels []string
	end := -1
	jumps := 0
	for {
		if off >= len(msg) {
			return "", 0, errors.New("name overflow")
		}
		l := int(msg[off])
		if l == 0 {
			off++
			if end < 0 {
				end = off
			}
			break
		}
		if l&0xc0 == 0xc0 {
			if off+1 >= len(msg) {
				return "", 0, errors.New("pointer overflow")
			}
			ptr := int(binary.BigEndian.Uint16(msg[off:off+2]) & 0x3fff)
			if end < 0 {
				end = off + 2
			}
			if ptr >= len(msg) {
				return "", 0, errors.New("bad pointer")
			}
			off = ptr
			jumps++
			if jumps > 32 {
				return "", 0, errors.New("compression loop")
			}
			continue
		}
		if off+1+l > len(msg) {
			return "", 0, errors.New("label overflow")
		}
		labels = append(labels, string(msg[off+1:off+1+l]))
		off += 1 + l
	}
	return cleanName(strings.Join(labels, ".")), end, nil
}

// isResponse reads the QR bit without decoding the message. A packet too short
// for a header counts as a response; Unmarshal rejects it anyway.
func isResponse(pkt []byte) bool {
	return len(pkt) < 12 || pkt[2]&0x80 != 0
}

// Marshal encodes the message into DNS wire format (uncompressed).
func (m *Message) Marshal() ([]byte, error) {
	buf := make([]byte, 12, 512)
	binary.BigEndian.PutUint16(buf[0:], m.ID)
	binary.BigEndian.PutUint16(buf[2:], m.Flags)
	binary.BigEndian.PutUint16(buf[4:], uint16(len(m.Questions)))
	binary.BigEndian.PutUint16(buf[6:], uint16(len(m.Answers)))
	for _, q := range m.Questions {
		n, err := encodeName(q.Name)
		if err != nil {
			return nil, err
		}
		buf = append(buf, n...)
		buf = binary.BigEndian.AppendUint16(buf, q.Type)
		buf = binary.BigEndian.AppendUint16(buf, q.Class)
	}
	for _, r := range m.Answers {
		n, err := encodeName(r.Name)
		if err != nil {
			return nil, err
		}
		buf = append(buf, n...)
		buf = binary.BigEndian.AppendUint16(buf, r.Type)
		buf = binary.BigEndian.AppendUint16(buf, r.Class)
		buf = binary.BigEndian.AppendUint32(buf, r.TTL)
		buf = binary.BigEndian.AppendUint16(buf, uint16(len(r.Data)))
		buf = append(buf, r.Data...)
	}
	return buf, nil
}

// Unmarshal decodes a DNS message; answer, authority and additional records
// are all collected into Answers.
func Unmarshal(data []byte) (*Message, error) {
	if len(data) < 12 {
		return nil, errors.New("short packet")
	}
	msg := &Message{
		ID:    binary.BigEndian.Uint16(data[0:]),
		Flags: binary.BigEndian.Uint16(data[2:]),
	}
	qd := int(binary.BigEndian.Uint16(data[4:]))
	an := int(binary.BigEndian.Uint16(data[6:]))
	ns := int(binary.BigEndian.Uint16(data[8:]))
	ar := int(binary.BigEndian.Uint16(data[10:]))
	off := 12
	for i := 0; i < qd; i++ {
		name, next, err := decodeName(data, off)
		if err != nil {
			return nil, err
		}
		if next+4 > len(data) {
			return nil, errors.New("truncated question")
		}
		msg.Questions = append(msg.Questions, Question{
			Name:  name,
			Type:  binary.BigEndian.Uint16(data[next:]),
			Class: binary.BigEndian.Uint16(data[next+2:]),
		})
		off = next + 4
	}
	total := an + ns + ar
	for i := 0; i < total; i++ {
		name, next, err := decodeName(data, off)
		if err != nil {
			return nil, err
		}
		if next+10 > len(data) {
			return nil, errors.New("truncated record")
		}
		typ := binary.BigEndian.Uint16(data[next:])
		cls := binary.BigEndian.Uint16(data[next+2:])
		ttl := binary.BigEndian.Uint32(data[next+4:])
		rdlen := int(binary.BigEndian.Uint16(data[next+8:]))
		start := next + 10
		if start+rdlen > len(data) {
			return nil, errors.New("truncated rdata")
		}
		rd := append([]byte(nil), data[start:start+rdlen]...)
		msg.Answers = append(msg.Answers, Record{Name: name, Type: typ, Class: cls &^ classFlush, TTL: ttl, Data: rd})
		off = start + rdlen
	}
	return msg, nil
}

func aData(ip net.IP) []byte {
	if v4 := ip.To4(); v4 != nil {
		return append([]byte(nil), v4...)
	}
	return nil
}

// nsecOnlyA states that name has A records and no other type.
func nsecOnlyA(name string) []byte {
	b, _ := encodeName(name)
	return append(b, 0, 1, 0x80>>TypeA) // window 0, one byte of type bits
}

func ptrData(name string) []byte {
	b, _ := encodeName(name)
	return b
}

func srvData(port uint16, target string) []byte {
	b := make([]byte, 6)
	binary.BigEndian.PutUint16(b[4:], port)
	t, _ := encodeName(target)
	return append(b, t...)
}

const maxTXTString = 255

func txtData(vals []string) []byte {
	var out []byte
	for _, v := range vals {
		if len(v) > maxTXTString {
			v = strings.ToValidUTF8(v[:maxTXTString], "")
		}
		out = append(out, byte(len(v)))
		out = append(out, v...)
	}
	if len(out) == 0 {
		out = append(out, 0)
	}
	return out
}

// SplitTXT joins items with commas under key and continues in key2, key3, ...
// when a string is full. Readers that know only key still get the first part.
func SplitTXT(key string, items []string) []string {
	var out []string
	cur := key + "="
	for _, item := range items {
		sep := ","
		if strings.HasSuffix(cur, "=") {
			sep = ""
		}
		if sep != "" && len(cur)+len(sep)+len(item) > maxTXTString {
			out = append(out, cur)
			cur, sep = fmt.Sprintf("%s%d=", key, len(out)+1), ""
		}
		cur += sep + item
	}
	return append(out, cur)
}

// JoinTXT reverses SplitTXT for the given TXT strings.
func JoinTXT(key string, txt []string) string {
	vals := map[string]string{}
	for _, kv := range txt {
		k, v, _ := strings.Cut(kv, "=")
		vals[k] = v
	}
	joined := vals[key]
	for n := 2; ; n++ {
		v, ok := vals[fmt.Sprintf("%s%d", key, n)]
		if !ok {
			return joined
		}
		joined += "," + v
	}
}

// ParseSRV extracts port and target from an SRV record.
func ParseSRV(r Record) (port uint16, target string, ok bool) {
	if r.Type != TypeSRV || len(r.Data) < 7 {
		return 0, "", false
	}
	port = binary.BigEndian.Uint16(r.Data[4:6])
	t, _, err := decodeName(r.Data, 6)
	if err != nil {
		return 0, "", false
	}
	return port, t, true
}

// ParseTXT decodes a TXT record into key=value strings.
func ParseTXT(r Record) []string {
	var out []string
	for i := 0; i < len(r.Data); {
		l := int(r.Data[i])
		i++
		if i+l > len(r.Data) {
			break
		}
		out = append(out, string(r.Data[i:i+l]))
		i += l
	}
	return out
}

// ParseIP extracts an IP from an A or AAAA record.
func ParseIP(r Record) net.IP {
	switch r.Type {
	case TypeA:
		if len(r.Data) == 4 {
			return net.IP(append([]byte(nil), r.Data...))
		}
	case TypeAAAA:
		if len(r.Data) == 16 {
			return net.IP(append([]byte(nil), r.Data...))
		}
	}
	return nil
}
