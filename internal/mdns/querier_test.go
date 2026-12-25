package mdns

import (
	"net"
	"reflect"
	"testing"
	"time"
)

func TestCollectGoodbye(t *testing.T) {
	a := Record{Name: "host.local", Type: TypeA, Class: ClassIN, TTL: 120, Data: []byte{192, 0, 2, 1}}
	b := a
	b.Data = []byte{192, 0, 2, 2}
	bye := a
	bye.TTL = 0
	fresh := a
	fresh.TTL = 300
	for _, tc := range []struct {
		name    string
		answers []Record
		want    []Record
	}{
		{"goodbye alone", []Record{bye}, nil},
		{"withdraw last answer", []Record{a, bye}, nil},
		{"withdraw only matching address", []Record{a, b, a, bye}, []Record{b}},
		{"goodbye before answer", []Record{bye, fresh}, []Record{fresh}},
		{"announce again after withdrawal", []Record{a, bye, fresh, fresh}, []Record{fresh}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := queuedAnswers(t, tc.answers)
			const timeout = 100 * time.Millisecond
			start := time.Now()
			got, err := collect(conn, timeout, 15*time.Millisecond, func(Record) bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); len(tc.want) == 0 && elapsed < timeout/2 {
				t.Errorf("no live answers but stopped after %v, timeout %v", elapsed, timeout)
			}
			if len(got) != len(tc.want) || len(got) > 0 && !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func queuedAnswers(t *testing.T, answers []Record) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	for _, r := range answers {
		pkt, err := (&Message{Flags: flagResponse, Answers: []Record{r}}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.WriteToUDP(pkt, conn.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}
