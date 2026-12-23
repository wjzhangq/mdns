package service

import (
	"strings"
	"testing"
)

func TestSystemdArg(t *testing.T) {
	cases := map[string]string{
		"dev-01":          "dev-01",
		"8080,3000":       "8080,3000",
		"":                `""`,
		"Build 01":        `"Build 01"`,
		"--name":          "--name",
		"100%":            "100%%",
		"a$b":             "a$$b",
		`C:\path with sp`: `"C:\\path with sp"`,
		`say "hi"`:        `"say \"hi\""`,
	}
	for in, want := range cases {
		if got := systemdArg(in); got != want {
			t.Errorf("systemdArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSetFlagReplacesEveryForm(t *testing.T) {
	got := setFlag([]string{"serve", "--log-file", "rel.log", "--host", "h", "-log-file=x"}, "log-file", `C:\abs\m.log`)
	want := []string{"serve", "--host", "h", "--log-file", `C:\abs\m.log`}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("setFlag = %q", got)
	}
}

func TestFlagValue(t *testing.T) {
	if v, ok := flagValue([]string{"serve", "--log-file", `D:\logs\m.log`, "--name=log-file"}, "log-file"); !ok || v != `D:\logs\m.log` {
		t.Fatalf("--log-file value = %q %v", v, ok)
	}
	if v, ok := flagValue([]string{"--log-file=x"}, "log-file"); !ok || v != "x" {
		t.Fatalf("--log-file=x = %q %v", v, ok)
	}
	if _, ok := flagValue([]string{"serve", "log-file", "--name", "x"}, "log-file"); ok {
		t.Fatal("positional value must not count as a flag")
	}
	if _, ok := flagValue([]string{"serve", "--log-file"}, "log-file"); ok {
		t.Fatal("a flag without a value must not count")
	}
}

func TestWinCommandLine(t *testing.T) {
	got := winCommandLine([]string{`C:\Program Files\mdnsd.exe`, "dev-01", "--name", "Build 01"})
	want := `"C:\Program Files\mdnsd.exe" "dev-01" "--name" "Build 01"`
	if got != want {
		t.Fatalf("winCommandLine = %q, want %q", got, want)
	}
	if got := winArg(`C:\path\`); got != `"C:\path\\"` {
		t.Fatalf("trailing backslash = %q", got)
	}
	if got := winArg(`a"b`); got != `"a\"b"` {
		t.Fatalf("embedded quote = %q", got)
	}
}
