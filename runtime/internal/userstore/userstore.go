package userstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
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

var tmpSeq atomic.Uint64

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
	Layout  paths.Layout
	Runner  execx.Runner
	Now     func() time.Time
	Context *ContextSpec
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func (s Store) withLock(fn func() error) error {
	if err := os.MkdirAll(s.Layout.DataDir, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(s.Layout.DataDir, ".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	return fn()
}

// Init prepares the draft directory, default prefs.json, jj repo (if available), and initial active snapshot.
func (s Store) Init(ctx context.Context) (Status, error) {
	var st Status
	err := s.withLock(func() error {
		draft := s.Layout.DraftDir()
		dirs := []string{
			draft,
			filepath.Join(draft, "widgets"),
			filepath.Join(draft, "themes"),
			filepath.Join(draft, "overrides"),
			filepath.Join(draft, "compositor"),
			s.Layout.SnapshotsDir(),
		}
		if s.Layout.StateDir != "" {
			dirs = append(dirs, s.Layout.StateDir)
		}

		for _, dir := range dirs {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}

		prefsPath := filepath.Join(draft, "prefs.json")
		if _, err := os.Stat(prefsPath); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(prefsPath, []byte(defaultPrefsJSON), 0o644); err != nil {
				return err
			}
		}

		if err := ensureGitignoreEntry(filepath.Join(draft, ".gitignore"), coreAgentsFile); err != nil {
			return err
		}
		if s.Context != nil {
			if err := s.syncContextLocked(*s.Context); err != nil {
				return err
			}
		}

		s.initJJ(ctx, draft)

		// os.Stat follows the active symlink, so dangling symlinks are also repaired.
		if _, err := os.Stat(s.Layout.ActiveLink()); err != nil {
			if _, err := s.keepLocked(ctx, "initial user overlay"); err != nil {
				return err
			}
		} else {
			cur, err := s.statusUnlocked()
			if err != nil {
				return err
			}
			if err := s.writeOverlayStatus(OverlayStatus{
				Previewing:     cur.Previewing,
				ActiveSnapshot: cur.ActiveSnapshot,
				LastRecovery:   cur.LastRecovery,
			}); err != nil {
				return err
			}
		}

		var err error
		st, err = s.statusUnlocked()
		return err
	})
	return st, err
}

// Preview atomically points the active symlink directly at draft/ for live previewing.
func (s Store) Preview(_ context.Context) (Status, error) {
	var st Status
	err := s.withLock(func() error {
		draft := s.Layout.DraftDir()
		if _, err := os.Stat(draft); err != nil {
			return fmt.Errorf("draft directory not initialized: %w", err)
		}

		hist, err := s.readHistory()
		if err != nil {
			return err
		}

		if err := atomicSymlink(draft, s.Layout.ActiveLink()); err != nil {
			return err
		}

		latestID := ""
		if len(hist.Snapshots) > 0 {
			latestID = hist.Snapshots[len(hist.Snapshots)-1]
		}

		if err := s.writeOverlayStatus(OverlayStatus{
			Previewing:     true,
			ActiveSnapshot: latestID,
		}); err != nil {
			return err
		}

		st, err = s.statusUnlocked()
		return err
	})
	return st, err
}

// Keep snapshots draft/ into an immutable directory and atomically swaps the active symlink.
func (s Store) Keep(ctx context.Context, message string) (string, error) {
	var id string
	err := s.withLock(func() error {
		var keepErr error
		id, keepErr = s.keepLocked(ctx, message)
		return keepErr
	})
	return id, err
}

func (s Store) keepLocked(ctx context.Context, message string) (string, error) {
	draft := s.Layout.DraftDir()
	if _, err := os.Stat(draft); err != nil {
		return "", fmt.Errorf("draft directory not initialized: %w", err)
	}
	if err := os.MkdirAll(s.Layout.SnapshotsDir(), 0o755); err != nil {
		return "", err
	}

	hist, err := s.readHistory()
	if err != nil {
		return "", err
	}

	// Stage snapshot copy into a temporary directory first so partial copies never pollute snapshots/.
	stageDir, err := os.MkdirTemp(s.Layout.SnapshotsDir(), ".snap-tmp-*")
	if err != nil {
		return "", err
	}
	staged := true
	defer func() {
		if staged {
			chmodTreeWritable(stageDir)
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := copyTree(draft, stageDir); err != nil {
		return "", err
	}

	baseID := fmt.Sprintf("snap-%d", s.now().UnixNano())
	id := baseID
	dest := filepath.Join(s.Layout.SnapshotsDir(), id)
	for suffix := 1; ; suffix++ {
		if _, statErr := os.Lstat(dest); statErr == nil {
			id = fmt.Sprintf("%s-%d", baseID, suffix)
			dest = filepath.Join(s.Layout.SnapshotsDir(), id)
			continue
		}
		if err := os.Rename(stageDir, dest); err == nil {
			staged = false
			break
		} else if os.IsExist(err) {
			id = fmt.Sprintf("%s-%d", baseID, suffix)
			dest = filepath.Join(s.Layout.SnapshotsDir(), id)
			continue
		} else {
			return "", err
		}
	}

	if message == "" {
		message = "knit user snapshot"
	}
	s.commitJJ(ctx, draft, message)

	if err := atomicSymlink(dest, s.Layout.ActiveLink()); err != nil {
		return "", err
	}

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
	var restored string
	err := s.withLock(func() error {
		hist, err := s.readHistory()
		if err != nil {
			return err
		}

		if s.isPreviewing() {
			if len(hist.Snapshots) < 1 {
				return errors.New("no kept snapshot to restore")
			}
			targetID := hist.Snapshots[len(hist.Snapshots)-1]
			targetDir, err := s.snapshotDir(targetID)
			if err != nil {
				return err
			}
			if err := atomicSymlink(targetDir, s.Layout.ActiveLink()); err != nil {
				return err
			}
			if err := syncDraftFromSnapshot(targetDir, s.Layout.DraftDir(), s.Layout.DataDir); err != nil {
				return err
			}
			if err := ensureGitignoreEntry(filepath.Join(s.Layout.DraftDir(), ".gitignore"), coreAgentsFile); err != nil {
				return err
			}
			if err := s.writeOverlayStatus(OverlayStatus{
				Previewing:     false,
				ActiveSnapshot: targetID,
			}); err != nil {
				return err
			}
			restored = targetID
			return nil
		}

		if len(hist.Snapshots) < 2 {
			return errors.New("no previous snapshot to restore")
		}

		prevID := hist.Snapshots[len(hist.Snapshots)-2]
		prevDir, err := s.snapshotDir(prevID)
		if err != nil {
			return err
		}

		if err := syncDraftFromSnapshot(prevDir, s.Layout.DraftDir(), s.Layout.DataDir); err != nil {
			return err
		}
		if err := ensureGitignoreEntry(filepath.Join(s.Layout.DraftDir(), ".gitignore"), coreAgentsFile); err != nil {
			return err
		}
		if err := atomicSymlink(prevDir, s.Layout.ActiveLink()); err != nil {
			return err
		}

		hist.Snapshots = hist.Snapshots[:len(hist.Snapshots)-1]
		if err := s.writeHistory(hist); err != nil {
			return err
		}

		if err := s.writeOverlayStatus(OverlayStatus{
			Previewing:     false,
			ActiveSnapshot: prevID,
		}); err != nil {
			return err
		}

		restored = prevID
		return nil
	})
	return restored, err
}

// Recover reverts the active symlink after a crash loop while preserving draft/ for inspection.
func (s Store) Recover(_ context.Context, reason string) (RecoveryResult, error) {
	var res RecoveryResult
	err := s.withLock(func() error {
		hist, err := s.readHistory()
		if err != nil {
			res = RecoveryResult{Action: "none"}
			return err
		}

		if s.isPreviewing() {
			for i := len(hist.Snapshots) - 1; i >= 0; i-- {
				targetID := hist.Snapshots[i]
				targetDir, dirErr := s.snapshotDir(targetID)
				if dirErr != nil {
					continue
				}
				if err := atomicSymlink(targetDir, s.Layout.ActiveLink()); err != nil {
					res = RecoveryResult{Action: "none"}
					return err
				}
				if err := s.writeOverlayStatus(OverlayStatus{
					Previewing:     false,
					ActiveSnapshot: targetID,
					LastRecovery:   reason,
				}); err != nil {
					res = RecoveryResult{Action: "none"}
					return err
				}
				res = RecoveryResult{
					Action:           "reverted-preview",
					RestoredSnapshot: targetID,
					DraftPreserved:   true,
				}
				return nil
			}
			res = RecoveryResult{Action: "none"}
			return ErrNothingToRecover
		}

		currentTarget, _ := os.Readlink(s.Layout.ActiveLink())
		currentBase := filepath.Base(currentTarget)

		// Walk backward to find an earlier existing snapshot distinct from the active one.
		for i := len(hist.Snapshots) - 2; i >= 0; i-- {
			prevID := hist.Snapshots[i]
			if prevID == currentBase {
				continue
			}
			prevDir, dirErr := s.snapshotDir(prevID)
			if dirErr != nil {
				continue
			}
			if err := atomicSymlink(prevDir, s.Layout.ActiveLink()); err != nil {
				res = RecoveryResult{Action: "none"}
				return err
			}
			hist.Snapshots = hist.Snapshots[:i+1]
			if err := s.writeHistory(hist); err != nil {
				res = RecoveryResult{Action: "none"}
				return err
			}
			if err := s.writeOverlayStatus(OverlayStatus{
				Previewing:     false,
				ActiveSnapshot: prevID,
				LastRecovery:   reason,
			}); err != nil {
				res = RecoveryResult{Action: "none"}
				return err
			}
			res = RecoveryResult{
				Action:           "rolled-back-snapshot",
				RestoredSnapshot: prevID,
				DraftPreserved:   true,
			}
			return nil
		}

		res = RecoveryResult{Action: "none"}
		return ErrNothingToRecover
	})
	return res, err
}

// Status reports the current active target, preview state, snapshot, and history depth.
func (s Store) Status() (Status, error) {
	return s.statusUnlocked()
}

func (s Store) statusUnlocked() (Status, error) {
	st := Status{
		DraftDir: s.Layout.DraftDir(),
	}
	_, draftErr := os.Stat(st.DraftDir)
	_, activeErr := os.Stat(s.Layout.ActiveLink())
	if draftErr == nil && activeErr == nil {
		st.Initialized = true
	}

	hist, _ := s.readHistory()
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

func (s Store) snapshotDir(id string) (string, error) {
	if !validSnapshotID(id) {
		return "", fmt.Errorf("invalid snapshot id %q", id)
	}
	dir := filepath.Join(s.Layout.SnapshotsDir(), id)
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("snapshot %s missing: %w", id, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("snapshot %s is not a directory", id)
	}
	return dir, nil
}

func validSnapshotID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	if filepath.Base(id) != id || strings.ContainsRune(id, filepath.Separator) {
		return false
	}
	return true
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
	_, _ = s.Runner.Run(ctx, "jj", "--no-pager", "-R", draft, "commit", "--message="+message)
}

func (s Store) readHistory() (history, error) {
	data, err := os.ReadFile(s.Layout.HistoryFile())
	if errors.Is(err, os.ErrNotExist) {
		return history{}, nil
	}
	if err != nil {
		return history{}, fmt.Errorf("read history.json: %w", err)
	}
	var h history
	if err := json.Unmarshal(data, &h); err != nil {
		return history{}, fmt.Errorf("corrupt history.json: %w", err)
	}
	for _, id := range h.Snapshots {
		if !validSnapshotID(id) {
			return history{}, fmt.Errorf("invalid snapshot id %q in history.json", id)
		}
	}
	return h, nil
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
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".knit-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func atomicSymlink(target, linkPath string) error {
	seq := tmpSeq.Add(1)
	tmp := fmt.Sprintf("%s.tmp.%d.%d.%d", linkPath, os.Getpid(), seq, time.Now().UnixNano())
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
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	evalSrc, err := filepath.EvalSymlinks(absSrc)
	if err != nil {
		return err
	}
	return filepath.WalkDir(absSrc, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(absSrc, path)
		if err != nil {
			return err
		}
		if rel == ".jj" || rel == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == coreAgentsFile {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		typ := d.Type()

		switch {
		case typ.IsDir():
			perm := fs.FileMode(0o755)
			if info, iErr := d.Info(); iErr == nil {
				perm = info.Mode().Perm()
			}
			// Ensure owner rwx so read-only /nix/store directories stay writable in draft/snapshots.
			return os.MkdirAll(target, perm|0o700)

		case typ&fs.ModeSymlink != 0:
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(linkTarget) {
				return fmt.Errorf("refusing to copy absolute symlink: %s -> %s", rel, linkTarget)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(path), linkTarget))
			if resolved != absSrc && !strings.HasPrefix(resolved, absSrc+string(filepath.Separator)) {
				return fmt.Errorf("refusing to copy symlink escaping tree: %s -> %s", rel, linkTarget)
			}
			if evalTarget, evalErr := filepath.EvalSymlinks(path); evalErr == nil {
				if evalTarget != evalSrc && !strings.HasPrefix(evalTarget, evalSrc+string(filepath.Separator)) {
					return fmt.Errorf("refusing to copy symlink resolving outside tree: %s -> %s", rel, linkTarget)
				}
				if info, sErr := os.Stat(evalTarget); sErr == nil && info.IsDir() {
					return fmt.Errorf("refusing to copy directory symlink: %s -> %s", rel, linkTarget)
				}
			}
			return os.Symlink(linkTarget, target)

		case typ.IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			// Ensure owner write bit so read-only /nix/store files can be overwritten/cleaned up.
			return os.WriteFile(target, data, info.Mode().Perm()|0o200)

		default:
			// Skip special files (FIFOs, sockets, device nodes).
			return nil
		}
	})
}

func chmodTreeWritable(root string) {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
}

func syncDraftFromSnapshot(snapshotDir, draftDir, dataDir string) error {
	stageDir, err := os.MkdirTemp(dataDir, ".draft-sync-*")
	if err != nil {
		return err
	}
	defer func() {
		chmodTreeWritable(stageDir)
		_ = os.RemoveAll(stageDir)
	}()

	if err := copyTree(snapshotDir, stageDir); err != nil {
		return err
	}

	entries, err := os.ReadDir(draftDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".jj" || entry.Name() == ".git" || entry.Name() == coreAgentsFile {
			continue
		}
		p := filepath.Join(draftDir, entry.Name())
		chmodTreeWritable(p)
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}

	stagedEntries, err := os.ReadDir(stageDir)
	if err != nil {
		return err
	}
	for _, entry := range stagedEntries {
		if err := os.Rename(filepath.Join(stageDir, entry.Name()), filepath.Join(draftDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
