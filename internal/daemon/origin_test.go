package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOriginSurvivesRestartWithoutHome(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AppData", "")
	t.Setenv("STATE_DIRECTORY", state)
	first, err := LoadOrigin("")
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrigin("")
	if err != nil || second != first {
		t.Fatalf("origin changed across restarts: %q -> %q (%v)", first, second, err)
	}
}

func TestOriginExplicitDirIsExclusive(t *testing.T) {
	t.Setenv("STATE_DIRECTORY", t.TempDir())
	env, err := LoadOrigin("")
	if err != nil {
		t.Fatal(err)
	}
	explicit, err := LoadOrigin(t.TempDir())
	if err != nil || explicit == env {
		t.Fatalf("--state-dir ignored: %q (%v)", explicit, err)
	}
}

func TestOriginFallsBackAndReportsFailure(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bad, good := filepath.Join(file, "sub"), t.TempDir()
	id, err := loadOrigin([]string{bad, good})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := loadOrigin([]string{bad, good}); err != nil || again != id {
		t.Fatalf("fallback not reused: %q -> %q (%v)", id, again, err)
	}
	for _, dirs := range [][]string{{bad}, nil} {
		if id, err := loadOrigin(dirs); err == nil || id == "" {
			t.Errorf("dirs %v: id=%q err=%v, want an ID and an error", dirs, id, err)
		}
	}
}
