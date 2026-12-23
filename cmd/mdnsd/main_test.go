package main

import (
	"reflect"
	"strings"
	"testing"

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
