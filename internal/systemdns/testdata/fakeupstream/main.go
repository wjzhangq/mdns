// Command fakeupstream is a minimal DNS server used by the --system-dns
// end-to-end script. It answers A queries for example.test with 192.0.2.123
// and returns NXDOMAIN for everything else.
package main

import (
	"encoding/binary"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
)

const (
	defaultAddr = "127.0.0.54:53"
	answerName  = "example.test"
	answerIP    = "192.0.2.123"
	answerTTL   = 60
)

func main() {
	addr := defaultAddr
	if len(os.Args) > 1 {
		addr = os.Args[1]
	}
	udp, err := net.ListenPacket("udp4", addr)
	if err != nil {
		log.Fatalf("listen udp %s: %v", addr, err)
	}
	tcp, err := net.Listen("tcp4", addr)
	if err != nil {
		log.Fatalf("listen tcp %s: %v", addr, err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		serveUDP(udp)
	}()
	go func() {
		defer wg.Done()
		serveTCP(tcp)
	}()
	wg.Wait()
}

func serveUDP(conn net.PacketConn) {
	buf := make([]byte, 65535)
	for {
		n, src, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		if reply := answer(buf[:n]); reply != nil {
			_, _ = conn.WriteTo(reply, src)
		}
	}
}

func serveTCP(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			for {
				var size [2]byte
				if _, err := io.ReadFull(c, size[:]); err != nil {
					return
				}
				msg := make([]byte, binary.BigEndian.Uint16(size[:]))
				if _, err := io.ReadFull(c, msg); err != nil {
					return
				}
				reply := answer(msg)
				if reply == nil {
					return
				}
				out := binary.BigEndian.AppendUint16(nil, uint16(len(reply)))
				if _, err := c.Write(append(out, reply...)); err != nil {
					return
				}
			}
		}()
	}
}

// answer builds a reply to a single-question query, or returns nil when the
// packet does not look like a query.
func answer(query []byte) []byte {
	if len(query) < 12 || query[2]&0x80 != 0 || binary.BigEndian.Uint16(query[4:]) != 1 {
		return nil
	}
	off := 12
	var labels []string
	for {
		if off >= len(query) {
			return nil
		}
		l := int(query[off])
		off++
		if l == 0 {
			break
		}
		if l > 63 || off+l > len(query) {
			return nil
		}
		labels = append(labels, strings.ToLower(string(query[off:off+l])))
		off += l
	}
	if off+4 > len(query) {
		return nil
	}
	name := strings.Join(labels, ".")
	qtype := binary.BigEndian.Uint16(query[off:])
	qclass := binary.BigEndian.Uint16(query[off+2:])
	end := off + 4

	out := append([]byte(nil), query[:end]...)
	out[2] = query[2]&0x01 | 0x84 // QR, AA
	out[3] = 0x80                 // RA
	clear(out[6:12])
	rcode := byte(3) // NXDOMAIN
	if name == answerName {
		rcode = 0
		if qtype == 1 && qclass == 1 { // A IN
			out = append(out, 0xc0, 12, 0, 1, 0, 1)
			out = binary.BigEndian.AppendUint32(out, answerTTL)
			out = binary.BigEndian.AppendUint16(out, 4)
			out = append(out, net.ParseIP(answerIP).To4()...)
			binary.BigEndian.PutUint16(out[6:], 1)
		}
	}
	out[3] |= rcode
	return out
}
