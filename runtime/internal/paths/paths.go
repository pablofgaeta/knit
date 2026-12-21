package paths

import (
	"os"
	"path/filepath"
)

// Layout holds resolved XDG directories for a knit user environment.
type Layout struct {
	DataDir    string
	StateDir   string
	RuntimeDir string
}

// Resolve computes the knit directory layout from standard XDG environment variables.
func Resolve() Layout {
	home, _ := os.UserHomeDir()

	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" && home != "" {
		dataHome = filepath.Join(home, ".local", "share")
	}

	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" && home != "" {
		stateHome = filepath.Join(home, ".local", "state")
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = os.TempDir()
	}

	return Layout{
		DataDir:    filepath.Join(dataHome, "knit"),
		StateDir:   filepath.Join(stateHome, "knit"),
		RuntimeDir: runtimeDir,
	}
}

func (l Layout) DraftDir() string          { return filepath.Join(l.DataDir, "draft") }
func (l Layout) SnapshotsDir() string      { return filepath.Join(l.DataDir, "snapshots") }
func (l Layout) ActiveLink() string        { return filepath.Join(l.DataDir, "active") }
func (l Layout) HistoryFile() string       { return filepath.Join(l.DataDir, "history.json") }
func (l Layout) StateFile() string         { return filepath.Join(l.StateDir, "state.json") }
func (l Layout) OverlayStatusFile() string { return filepath.Join(l.StateDir, "overlay.json") }
func (l Layout) DevPathFile() string       { return filepath.Join(l.RuntimeDir, "knit-dev.path") }
func (l Layout) SocketFile() string        { return filepath.Join(l.RuntimeDir, "knit.sock") }
