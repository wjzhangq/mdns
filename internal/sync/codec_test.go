package sync

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

func TestDecodeRoundTrip(t *testing.T) {
	m := Message{
		Type:   TypeAnnounce,
		Origin: "origin-1",
		Seq:    42,
		Entries: []registry.Entry{
			{
				Origin:     "origin-1",
				Hostname:   "dev-box",
				OSHostname: "macbook",
				IPs:        []net.IP{net.ParseIP("192.0.2.10")},
				Services:   []registry.Service{{Port: 8080, State: "open"}},
			},
		},
	}
	b, err := marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !isGzip(b) {
		t.Fatalf("expected gzip payload for large message, got %d bytes starting %x", len(b), b[:2])
	}
	got, err := decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != m.Type || got.Origin != m.Origin || got.Seq != m.Seq || len(got.Entries) != 1 || got.Entries[0].Hostname != "dev-box" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestDecodePlainJSONCompat(t *testing.T) {
	// Old peers send plain JSON without gzip.
	plain := []byte(`{"type":"announce","origin":"old","seq":7}`)
	if isGzip(plain) {
		t.Fatal("plain JSON must not be detected as gzip")
	}
	got, err := decode(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != TypeAnnounce || got.Origin != "old" || got.Seq != 7 {
		t.Fatalf("unexpected decode: %+v", got)
	}
}

func TestDecodeRejectsBadGzip(t *testing.T) {
	bad := append([]byte{0x1f, 0x8b}, []byte("not a gzip stream")...)
	if _, err := decode(bad); err == nil {
		t.Fatal("expected error for corrupted gzip payload")
	}
}

func TestMarshalSkipsSmallMessages(t *testing.T) {
	// Tiny messages stay plain JSON so they remain readable and cheap.
	m := Message{Type: TypeBye, Origin: "o"}
	b, err := marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if isGzip(b) {
		t.Fatalf("small message should stay plain, got gzip")
	}
	var decoded Message
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("expected plain JSON, got %x: %v", b[:min(8, len(b))], err)
	}
	if decoded.Type != TypeBye {
		t.Fatalf("decoded type = %q", decoded.Type)
	}
}

func TestGzipActuallyShrinksPayload(t *testing.T) {
	// A realistic snapshot chunk must compress meaningfully.
	entries := make([]registry.Entry, 4)
	for i := range entries {
		entries[i] = registry.Entry{
			Origin:     "origin-abc",
			Hostname:   strings.Repeat("h", 8) + string(rune('a'+i)),
			OSHostname: "workstation-01",
			IPs:        []net.IP{net.ParseIP("192.168.1." + string(rune('1'+i)))},
			Services: []registry.Service{
				{Port: 22, State: "open", Types: []string{"ssh"}, CheckedAt: time.Now(), ChangedAt: time.Now()},
				{Port: 8080, State: "open", Types: []string{"http", "openai-compatible"}, CheckedAt: time.Now(), ChangedAt: time.Now()},
			},
		}
	}
	m := Message{Type: TypeSnapshot, Origin: "origin-abc", Entries: entries, Chunk: 0, Chunks: 7}
	plain, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if len(packed) >= len(plain) {
		t.Fatalf("gzip should shrink payload: plain=%d packed=%d", len(plain), len(packed))
	}
	// Decompressed size must equal the JSON encoding length.
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != len(plain) {
		t.Fatalf("decompressed size %d, want %d", len(raw), len(plain))
	}
}
