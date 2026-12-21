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
  "userWidgets": []
}
`

// ErrNothingToRecover indicates no earlier snapshot exists to restore.
var ErrNothingToRecover = errors.New("no previous snapshot available for recovery")

// Status summarizes the state of the user overlay store.
type Status struct {
	Initialized    bool   `json:"initialized"`
	DraftDir       string `json:"draftDir"`
	ActiveTarget   string `json:"activeTarget"`
	ActiveSnapshot string `json:"activeSnapshot"`
	Previewing     bool   `json:"previewing"`
	HistoryDepth   int    `json:"historyDepth"`
	LastRecovery   string `json:"lastRecovery,omitempty"`
}

// OverlayStatus is written atomically to state/overlay.json for QML FileView reactivity.
type OverlayStatus struct {
	Previewing     bool   `json:"previewing"`
	ActiveSnapshot string `json:"activeSnapshot"`
	LastRecovery   string `json:"lastRecovery,omitempty"`
}

// RecoveryResult describes what Recover did after a crash loop.
type RecoveryResult struct {
	Action           string `json:"action"`
	RestoredSnapshot string `json:"restoredSnapshot"`
	DraftPreserved   bool   `json:"draftPreserved"`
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
	dirs := []string{
		draft,
		filepath.Join(draft, "widgets"),
		filepath.Join(draft, "themes"),
		filepath.Join(draft, "overrides"),
		s.Layout.SnapshotsDir(),
	}
	if s.Layout.StateDir != "" {
		dirs = append(dirs, s.Layout.StateDir)
	}

	for _, dir := range dirs {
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
	} else {
		st, err := s.Status()
		if err != nil {
			return Status{}, err
		}
		if err := s.writeOverlayStatus(OverlayStatus{
			Previewing:     st.Previewing,
			ActiveSnapshot: st.ActiveSnapshot,
			LastRecovery:   st.LastRecovery,
		}); err != nil {
			return Status{}, err
		}
	}

	return s.Status()
}

// Preview atomically points the active symlink directly at draft/ for live previewing.
func (s Store) Preview(_ context.Context) (Status, error) {
	draft := s.Layout.DraftDir()
	if _, err := os.Stat(draft); err != nil {
		return Status{}, fmt.Errorf("draft directory not initialized: %w", err)
	}

	if err := atomicSymlink(draft, s.Layout.ActiveLink()); err != nil {
		return Status{}, err
	}

	hist := s.readHistory()
	latestID := ""
	if len(hist.Snapshots) > 0 {
		latestID = hist.Snapshots[len(hist.Snapshots)-1]
	}

	if err := s.writeOverlayStatus(OverlayStatus{
		Previewing:     true,
		ActiveSnapshot: latestID,
	}); err != nil {
		return Status{}, err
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

	if err := s.writeOverlayStatus(OverlayStatus{
		Previewing:     false,
		ActiveSnapshot: id,
	}); err != nil {
		return "", err
	}

	return id, nil
}

// Undo restores the last kept snapshot (if previewing) or rolls back one snapshot, syncing draft/.
func (s Store) Undo(_ context.Context) (string, error) {
	hist := s.readHistory()

	if s.isPreviewing() {
		if len(hist.Snapshots) < 1 {
			return "", errors.New("no kept snapshot to restore")
		}
		targetID := hist.Snapshots[len(hist.Snapshots)-1]
		targetDir := filepath.Join(s.Layout.SnapshotsDir(), targetID)
		if _, err := os.Stat(targetDir); err != nil {
			return "", fmt.Errorf("kept snapshot %s missing: %w", targetID, err)
		}

		if err := atomicSymlink(targetDir, s.Layout.ActiveLink()); err != nil {
			return "", err
		}
		if err := syncDraftFromSnapshot(targetDir, s.Layout.DraftDir()); err != nil {
			return "", err
		}
		if err := s.writeOverlayStatus(OverlayStatus{
			Previewing:     false,
			ActiveSnapshot: targetID,
		}); err != nil {
			return "", err
		}
		return targetID, nil
	}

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

	if err := s.writeOverlayStatus(OverlayStatus{
		Previewing:     false,
		ActiveSnapshot: prevID,
	}); err != nil {
		return "", err
	}

	return prevID, nil
}

// Recover reverts the active symlink after a crash loop while preserving draft/ for inspection.
func (s Store) Recover(_ context.Context, reason string) (RecoveryResult, error) {
	hist := s.readHistory()

	if s.isPreviewing() {
		if len(hist.Snapshots) < 1 {
			return RecoveryResult{Action: "none"}, ErrNothingToRecover
		}
		targetID := hist.Snapshots[len(hist.Snapshots)-1]
		targetDir := filepath.Join(s.Layout.SnapshotsDir(), targetID)
		if _, err := os.Stat(targetDir); err != nil {
			return RecoveryResult{Action: "none"}, fmt.Errorf("kept snapshot %s missing: %w", targetID, err)
		}
		if err := atomicSymlink(targetDir, s.Layout.ActiveLink()); err != nil {
			return RecoveryResult{Action: "none"}, err
		}
		if err := s.writeOverlayStatus(OverlayStatus{
			Previewing:     false,
			ActiveSnapshot: targetID,
			LastRecovery:   reason,
		}); err != nil {
			return RecoveryResult{Action: "none"}, err
		}
		return RecoveryResult{
			Action:           "reverted-preview",
			RestoredSnapshot: targetID,
			DraftPreserved:   true,
		}, nil
	}

	if len(hist.Snapshots) < 2 {
		return RecoveryResult{Action: "none"}, ErrNothingToRecover
	}

	prevID := hist.Snapshots[len(hist.Snapshots)-2]
	prevDir := filepath.Join(s.Layout.SnapshotsDir(), prevID)
	if _, err := os.Stat(prevDir); err != nil {
		return RecoveryResult{Action: "none"}, fmt.Errorf("previous snapshot %s missing: %w", prevID, err)
	}

	if err := atomicSymlink(prevDir, s.Layout.ActiveLink()); err != nil {
		return RecoveryResult{Action: "none"}, err
	}

	hist.Snapshots = hist.Snapshots[:len(hist.Snapshots)-1]
	if err := s.writeHistory(hist); err != nil {
		return RecoveryResult{Action: "none"}, err
	}

	if err := s.writeOverlayStatus(OverlayStatus{
		Previewing:     false,
		ActiveSnapshot: prevID,
		LastRecovery:   reason,
	}); err != nil {
		return RecoveryResult{Action: "none"}, err
	}

	return RecoveryResult{
		Action:           "rolled-back-snapshot",
		RestoredSnapshot: prevID,
		DraftPreserved:   true,
	}, nil
}

// Status reports the current active target, preview state, snapshot, and history depth.
func (s Store) Status() (Status, error) {
	st := Status{
		DraftDir: s.Layout.DraftDir(),
	}
	if _, err := os.Stat(st.DraftDir); err == nil {
		st.Initialized = true
	}

	hist := s.readHistory()
	st.HistoryDepth = len(hist.Snapshots)

	if target, err := os.Readlink(s.Layout.ActiveLink()); err == nil {
		st.ActiveTarget = target
		if filepath.Clean(target) == filepath.Clean(s.Layout.DraftDir()) {
			st.Previewing = true
			if len(hist.Snapshots) > 0 {
				st.ActiveSnapshot = hist.Snapshots[len(hist.Snapshots)-1]
			}
		} else {
			st.ActiveSnapshot = filepath.Base(target)
		}
	}

	overlay := s.readOverlayStatus()
	st.LastRecovery = overlay.LastRecovery

	return st, nil
}

func (s Store) isPreviewing() bool {
	target, err := os.Readlink(s.Layout.ActiveLink())
	if err != nil {
		return false
	}
	return filepath.Clean(target) == filepath.Clean(s.Layout.DraftDir())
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
	return atomicWriteFile(s.Layout.HistoryFile(), append(data, '\n'), 0o644)
}

func (s Store) readOverlayStatus() OverlayStatus {
	if s.Layout.StateDir == "" {
		return OverlayStatus{}
	}
	data, err := os.ReadFile(s.Layout.OverlayStatusFile())
	if err != nil {
		return OverlayStatus{}
	}
	var o OverlayStatus
	if err := json.Unmarshal(data, &o); err != nil {
		return OverlayStatus{}
	}
	return o
}

func (s Store) writeOverlayStatus(o OverlayStatus) error {
	if s.Layout.StateDir == "" {
		return nil
	}
	data, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.Layout.OverlayStatusFile(), append(data, '\n'), 0o644)
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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
