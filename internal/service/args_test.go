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
