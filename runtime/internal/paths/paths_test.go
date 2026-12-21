package paths

import (
	"path/filepath"
	"testing"
)

func TestResolveRespectsXDGEnvVars(t *testing.T) {
	root := t.TempDir()
	dataHome := filepath.Join(root, "data")
	stateHome := filepath.Join(root, "state")
	runtimeDir := filepath.Join(root, "run")

	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	layout := Resolve()

	cases := []struct {
		name string
		got  string
		want string
	}{
		{"DraftDir", layout.DraftDir(), filepath.Join(dataHome, "knit", "draft")},
		{"SnapshotsDir", layout.SnapshotsDir(), filepath.Join(dataHome, "knit", "snapshots")},
		{"ActiveLink", layout.ActiveLink(), filepath.Join(dataHome, "knit", "active")},
		{"HistoryFile", layout.HistoryFile(), filepath.Join(dataHome, "knit", "history.json")},
		{"StateFile", layout.StateFile(), filepath.Join(stateHome, "knit", "state.json")},
		{"OverlayStatusFile", layout.OverlayStatusFile(), filepath.Join(stateHome, "knit", "overlay.json")},
		{"DevPathFile", layout.DevPathFile(), filepath.Join(runtimeDir, "knit-dev.path")},
		{"SocketFile", layout.SocketFile(), filepath.Join(runtimeDir, "knit.sock")},
	}

	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}
