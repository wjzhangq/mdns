package daemon

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/registry"
)

func TestBuildTXTServices(t *testing.T) {
	e := registry.Entry{
		Origin: "o1", OSHostname: "box", Domain: "dev.corp", Seq: 3,
		Services: []registry.Service{
			{Port: 8080, Types: []string{"openai-compatible", "http"}, State: "open"},
			{Port: 5173, Types: []string{"video"}, State: "closed"},
		},
	}
	txt := strings.Join(buildTXT(e), "\n")
	for _, want := range []string{
		"svc=8080:openai-compatible+http:o,5173:video:c",
		"ports=8080:o,5173:c",
		"domain=dev.corp",
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("TXT missing %q:\n%s", want, txt)
		}
	}
}

func TestCompactServicesUntyped(t *testing.T) {
	got := compactServices([]registry.Service{{Port: 22, State: "open"}, {Port: 80, State: "closed"}})
	if got != "22::o,80::c" {
		t.Fatalf("compactServices = %q", got)
	}
}

func TestWithChangeTimes(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(15 * time.Second)
	first := withChangeTimes(nil, []registry.Service{{Port: 22, State: "open", CheckedAt: t0}, {Port: 80, State: "closed", CheckedAt: t0}})
	if !first[0].ChangedAt.Equal(t0) || !first[1].ChangedAt.Equal(t0) {
		t.Fatalf("first probe should stamp ChangedAt: %+v", first)
	}
	next := withChangeTimes(first, []registry.Service{{Port: 22, State: "open", CheckedAt: t1}, {Port: 80, State: "open", CheckedAt: t1}})
	if !next[0].ChangedAt.Equal(t0) {
		t.Fatalf("unchanged port must keep ChangedAt: %+v", next[0])
	}
	if !next[1].ChangedAt.Equal(t1) {
		t.Fatalf("changed port must take the probe time: %+v", next[1])
	}
}

func TestDescribeConflictMarksSelf(t *testing.T) {
	msg := describeConflict("dev", registry.Conflict{Reason: registry.ConflictDuplicate, Claims: []registry.Claim{{Origin: "me"}, {Origin: "other"}}}, "me")
	if !strings.Contains(msg, "me(self)") || !strings.Contains(msg, "another node is announcing this host's name") {
		t.Fatalf("got %q", msg)
	}
}

func TestServicesForAttachesTypes(t *testing.T) {
	cfg := config.Config{Services: []config.ServiceSpec{
		{Port: 8080, Types: []string{"http", "openai-compatible"}},
		{Port: 22},
	}}
	probed := []registry.Service{{Port: 8080, State: "open"}, {Port: 22, State: "closed"}}
	got := servicesFor(cfg, probed)
	if len(got) != 2 || !reflect.DeepEqual(got[0].Types, []string{"http", "openai-compatible"}) || len(got[1].Types) != 0 {
		t.Fatalf("servicesFor = %+v", got)
	}
	if got[0].State != "open" || got[1].State != "closed" {
		t.Fatalf("states lost: %+v", got)
	}
}
