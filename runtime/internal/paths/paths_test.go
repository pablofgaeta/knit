package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveRespectsXDGEnvVars(t *testing.T) {
	root := t.TempDir()
	configHome := filepath.Join(root, "config")
	dataHome := filepath.Join(root, "data")
	stateHome := filepath.Join(root, "state")
	runtimeDir := filepath.Join(root, "run")

	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	layout := Resolve()

	cases := []struct {
		name string
		got  string
		want string
	}{
		{"ConfigDir", layout.ConfigDir, filepath.Join(configHome, "knit")},
		{"DefaultsFile", layout.DefaultsFile(), filepath.Join(configHome, "knit", "defaults.json")},
		{"DraftDir", layout.DraftDir(), filepath.Join(dataHome, "knit", "draft")},
		{"SnapshotsDir", layout.SnapshotsDir(), filepath.Join(dataHome, "knit", "snapshots")},
		{"ActiveLink", layout.ActiveLink(), filepath.Join(dataHome, "knit", "active")},
		{"HistoryFile", layout.HistoryFile(), filepath.Join(dataHome, "knit", "history.json")},
		{"StateFile", layout.StateFile(), filepath.Join(stateHome, "knit", "state.json")},
		{"OverlayStatusFile", layout.OverlayStatusFile(), filepath.Join(stateHome, "knit", "overlay.json")},
		{"TranscriptsDir", layout.TranscriptsDir(), filepath.Join(stateHome, "knit", "transcripts")},
		{"DevPathFile", layout.DevPathFile(), filepath.Join(runtimeDir, "knit", "knit-dev.path")},
		{"SocketFile", layout.SocketFile(), filepath.Join(runtimeDir, "knit", "knit.sock")},
	}

	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestEnsurePrivateDirCreates0700AndRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	priv := filepath.Join(root, "knit-run")
	if err := EnsurePrivateDir(priv); err != nil {
		t.Fatalf("EnsurePrivateDir failed: %v", err)
	}
	info, err := os.Lstat(priv)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("got perm %o, want 0700", info.Mode().Perm())
	}

	link := filepath.Join(root, "link")
	if err := os.Symlink(priv, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(link); err == nil {
		t.Fatal("expected EnsurePrivateDir to reject symlink")
	}
}
