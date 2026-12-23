package service

import "testing"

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

func TestHasFlag(t *testing.T) {
	args := []string{"serve", "--log-file", "x", "--name=log-file"}
	if !hasFlag(args, "log-file") {
		t.Fatal("--log-file should be found")
	}
	if !hasFlag([]string{"--log-file=x"}, "log-file") {
		t.Fatal("--log-file=x should be found")
	}
	if hasFlag([]string{"serve", "log-file", "--name", "x"}, "log-file") {
		t.Fatal("positional value must not count as a flag")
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
