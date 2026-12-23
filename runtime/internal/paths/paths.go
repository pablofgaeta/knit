package paths

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"syscall"
)

// Layout holds resolved XDG directories for a knit user environment.
type Layout struct {
	ConfigDir  string
	DataDir    string
	StateDir   string
	RuntimeDir string
}

// Resolve computes the knit directory layout from standard XDG environment variables.
func Resolve() Layout {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		if u, uErr := user.Current(); uErr == nil {
			home = u.HomeDir
		}
	}

	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" && home != "" {
		configHome = filepath.Join(home, ".config")
	}

	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" && home != "" {
		dataHome = filepath.Join(home, ".local", "share")
	}

	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" && home != "" {
		stateHome = filepath.Join(home, ".local", "state")
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir != "" {
		runtimeDir = filepath.Join(runtimeDir, "knit")
	} else {
		runtimeDir = filepath.Join(os.TempDir(), fmt.Sprintf("knit-%d", os.Getuid()))
	}

	return Layout{
		ConfigDir:  filepath.Join(configHome, "knit"),
		DataDir:    filepath.Join(dataHome, "knit"),
		StateDir:   filepath.Join(stateHome, "knit"),
		RuntimeDir: runtimeDir,
	}
}

// EnsurePrivateDir creates dir with 0700 permissions and verifies it is a real directory
// owned by the current user with no group or world permissions.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create private dir %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat private dir %s: %w", dir, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("runtime path %s is not a real directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("runtime directory %s is not owned by current user", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("chmod private dir %s: %w", dir, err)
		}
	}
	return nil
}

func (l Layout) DefaultsFile() string      { return filepath.Join(l.ConfigDir, "defaults.json") }
func (l Layout) DraftDir() string          { return filepath.Join(l.DataDir, "draft") }
func (l Layout) SnapshotsDir() string      { return filepath.Join(l.DataDir, "snapshots") }
func (l Layout) ActiveLink() string        { return filepath.Join(l.DataDir, "active") }
func (l Layout) HistoryFile() string       { return filepath.Join(l.DataDir, "history.json") }
func (l Layout) StateFile() string         { return filepath.Join(l.StateDir, "state.json") }
func (l Layout) OverlayStatusFile() string { return filepath.Join(l.StateDir, "overlay.json") }
func (l Layout) TranscriptsDir() string    { return filepath.Join(l.StateDir, "transcripts") }
func (l Layout) DevPathFile() string       { return filepath.Join(l.RuntimeDir, "knit-dev.path") }
func (l Layout) SocketFile() string        { return filepath.Join(l.RuntimeDir, "knit.sock") }
