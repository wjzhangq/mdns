package mdns

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMessageRoundTrip(t *testing.T) {
	msg := &Message{
		Questions: []Question{{Name: "dev-01.local", Type: TypeA, Class: ClassIN}},
		Answers: []Record{
			{Name: "dev-01.local", Type: TypeA, Class: ClassIN | classFlush, TTL: 120, Data: aData(net.ParseIP("192.168.1.10"))},
			{Name: ServiceType, Type: TypePTR, Class: ClassIN, TTL: 120, Data: ptrData("dev-01." + ServiceType)},
			{Name: "dev-01." + ServiceType, Type: TypeSRV, Class: ClassIN | classFlush, TTL: 120, Data: srvData(5354, "dev-01.local")},
			{Name: "dev-01." + ServiceType, Type: TypeTXT, Class: ClassIN | classFlush, TTL: 120, Data: txtData([]string{"id=abc", "os=mac"})},
			{Name: "dev-01.local", Type: TypeNSEC, Class: ClassIN | classFlush, TTL: 120, Data: nsecOnlyA("dev-01.local")},
		},
	}
	b, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Questions) != 1 || len(got.Answers) != 5 {
		t.Fatalf("got %d questions, %d answers", len(got.Questions), len(got.Answers))
	}
	if ip := ParseIP(got.Answers[0]); ip.String() != "192.168.1.10" {
		t.Fatalf("A record = %v", ip)
	}
	if port, target, ok := ParseSRV(got.Answers[2]); !ok || port != 5354 || target != "dev-01.local" {
		t.Fatalf("SRV = %d %q %v", port, target, ok)
	}
	if txt := ParseTXT(got.Answers[3]); len(txt) != 2 || txt[0] != "id=abc" {
		t.Fatalf("TXT = %v", txt)
	}
}

func TestIsResponse(t *testing.T) {
	query, _ := (&Message{Questions: []Question{{Name: "a.local", Type: TypeA, Class: ClassIN}}}).Marshal()
	answer, _ := (&Message{Flags: flagResponse | flagAA}).Marshal()
	if isResponse(query) || !isResponse(answer) || !isResponse(answer[:11]) {
		t.Fatal("QR bit misread")
	}
}

func TestNameCompressionDecode(t *testing.T) {
	// Header + question "a.local" then an answer whose name is a pointer to offset 12.
	q := []byte{1, 'a', 5, 'l', 'o', 'c', 'a', 'l', 0, 0, 1, 0, 1}
	pkt := append([]byte{0, 0, 0x84, 0, 0, 0, 0, 0, 0, 1, 0, 0}, q...)
	pkt = append(pkt, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 120, 0, 4, 10, 0, 0, 1)
	m, err := Unmarshal(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Answers) != 1 || m.Answers[0].Name != "a.local" {
		t.Fatalf("bad answer: %+v", m.Answers)
	}
}

func TestSplitTXT(t *testing.T) {
	var items []string
	for i := 0; i < 60; i++ {
		items = append(items, fmt.Sprintf("%d:openai-compatible:o", 8000+i))
	}
	txt := SplitTXT("svc", items)
	if len(txt) < 2 || !strings.HasPrefix(txt[0], "svc=8000:") || !strings.HasPrefix(txt[1], "svc2=80") {
		t.Fatalf("txt = %q", txt)
	}
	for _, s := range txt {
		if len(s) > maxTXTString {
			t.Fatalf("string of %d bytes", len(s))
		}
	}
	decoded := ParseTXT(Record{Type: TypeTXT, Data: txtData(txt)})
	if got := JoinTXT("svc", decoded); got != strings.Join(items, ",") {
		t.Fatalf("joined = %q", got)
	}
}

func TestLongTXTValueKeepsWholeRunes(t *testing.T) {
	txt := ParseTXT(Record{Type: TypeTXT, Data: txtData([]string{"name=" + strings.Repeat("\u4e3b", 100)})})
	if len(txt) != 1 || len(txt[0]) > maxTXTString || !utf8.ValidString(txt[0]) {
		t.Fatalf("txt = %q", txt)
	}
}
