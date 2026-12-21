package userstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/execx"
	"github.com/pablofgaeta/knit/runtime/internal/paths"
)

const defaultPrefsJSON = `{
  "schemaVersion": 1,
  "colorScheme": "dark",
  "lightWallpaper": "",
  "darkWallpaper": "",
  "userWidgets": []
}
`

// Status summarizes the state of the user overlay store.
type Status struct {
	Initialized    bool   `json:"initialized"`
	DraftDir       string `json:"draftDir"`
	ActiveSnapshot string `json:"activeSnapshot"`
	HistoryDepth   int    `json:"historyDepth"`
}

type history struct {
	Snapshots []string `json:"snapshots"`
}

// Store manages the draft -> atomic active snapshot user overlay.
type Store struct {
	Layout paths.Layout
	Runner execx.Runner
	Now    func() time.Time
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

// Init prepares the draft directory, default prefs.json, jj repo (if available), and initial active snapshot.
func (s Store) Init(ctx context.Context) (Status, error) {
	draft := s.Layout.DraftDir()
	widgets := filepath.Join(draft, "widgets")
	snapshots := s.Layout.SnapshotsDir()

	for _, dir := range []string{draft, widgets, snapshots} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Status{}, err
		}
	}

	prefsPath := filepath.Join(draft, "prefs.json")
	if _, err := os.Stat(prefsPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(prefsPath, []byte(defaultPrefsJSON), 0o644); err != nil {
			return Status{}, err
		}
	}

	s.initJJ(ctx, draft)

	if _, err := os.Lstat(s.Layout.ActiveLink()); errors.Is(err, os.ErrNotExist) {
		if _, err := s.Keep(ctx, "initial user overlay"); err != nil {
			return Status{}, err
		}
	}

	return s.Status()
}

// Keep snapshots draft/ into an immutable directory and atomically swaps the active symlink.
func (s Store) Keep(ctx context.Context, message string) (string, error) {
	draft := s.Layout.DraftDir()
	if _, err := os.Stat(draft); err != nil {
		return "", fmt.Errorf("draft directory not initialized: %w", err)
	}

	if message == "" {
		message = "knit user snapshot"
	}
	s.commitJJ(ctx, draft, message)

	id := fmt.Sprintf("snap-%d", s.now().UnixNano())
	dest := filepath.Join(s.Layout.SnapshotsDir(), id)
	if err := copyTree(draft, dest); err != nil {
		return "", err
	}

	if err := atomicSymlink(dest, s.Layout.ActiveLink()); err != nil {
		return "", err
	}

	hist := s.readHistory()
	hist.Snapshots = append(hist.Snapshots, id)
	if err := s.writeHistory(hist); err != nil {
		return "", err
	}

	return id, nil
}

// Undo atomically rolls the active symlink back to the previous snapshot and restores draft/.
func (s Store) Undo(_ context.Context) (string, error) {
	hist := s.readHistory()
	if len(hist.Snapshots) < 2 {
		return "", errors.New("no previous snapshot to restore")
	}

	prevID := hist.Snapshots[len(hist.Snapshots)-2]
	prevDir := filepath.Join(s.Layout.SnapshotsDir(), prevID)
	if _, err := os.Stat(prevDir); err != nil {
		return "", fmt.Errorf("previous snapshot %s missing: %w", prevID, err)
	}

	if err := atomicSymlink(prevDir, s.Layout.ActiveLink()); err != nil {
		return "", err
	}

	if err := syncDraftFromSnapshot(prevDir, s.Layout.DraftDir()); err != nil {
		return "", err
	}

	hist.Snapshots = hist.Snapshots[:len(hist.Snapshots)-1]
	if err := s.writeHistory(hist); err != nil {
		return "", err
	}

	return prevID, nil
}

// Status reports the current active snapshot and history depth.
func (s Store) Status() (Status, error) {
	st := Status{
		DraftDir: s.Layout.DraftDir(),
	}
	if _, err := os.Stat(st.DraftDir); err == nil {
		st.Initialized = true
	}
	if target, err := os.Readlink(s.Layout.ActiveLink()); err == nil {
		st.ActiveSnapshot = filepath.Base(target)
	}
	hist := s.readHistory()
	st.HistoryDepth = len(hist.Snapshots)
	return st, nil
}

func (s Store) initJJ(ctx context.Context, draft string) {
	if s.Runner == nil {
		return
	}
	if _, err := s.Runner.LookPath("jj"); err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(draft, ".jj")); err == nil {
		return
	}
	_, _ = s.Runner.Run(ctx, "jj", "--no-pager", "git", "init", "--colocate", draft)
}

func (s Store) commitJJ(ctx context.Context, draft, message string) {
	if s.Runner == nil {
		return
	}
	if _, err := os.Stat(filepath.Join(draft, ".jj")); err != nil {
		return
	}
	_, _ = s.Runner.Run(ctx, "jj", "--no-pager", "-R", draft, "commit", "-m", message)
}

func (s Store) readHistory() history {
	data, err := os.ReadFile(s.Layout.HistoryFile())
	if err != nil {
		return history{}
	}
	var h history
	if err := json.Unmarshal(data, &h); err != nil {
		return history{}
	}
	return h
}

func (s Store) writeHistory(h history) error {
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.Layout.HistoryFile(), append(data, '\n'), 0o644)
}

func atomicSymlink(target, linkPath string) error {
	tmp := fmt.Sprintf("%s.tmp.%d", linkPath, time.Now().UnixNano())
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == ".jj" || rel == ".git" {
			return filepath.SkipDir
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

func syncDraftFromSnapshot(snapshotDir, draftDir string) error {
	entries, err := os.ReadDir(draftDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".jj" || entry.Name() == ".git" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(draftDir, entry.Name())); err != nil {
			return err
		}
	}
	return copyTree(snapshotDir, draftDir)
}
