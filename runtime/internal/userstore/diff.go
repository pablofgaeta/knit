package userstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OverlayChanges classifies which categories of files changed in draft/.
type OverlayChanges struct {
	Prefs      bool
	Widgets    bool
	Overrides  bool
	Compositor bool
	Other      bool
}

// Any reports whether at least one category changed.
func (c OverlayChanges) Any() bool {
	return c.Prefs || c.Widgets || c.Overrides || c.Compositor || c.Other
}

// FullReloadChanges returns an OverlayChanges value requesting a full desktop reload.
func FullReloadChanges() OverlayChanges {
	return OverlayChanges{
		Prefs:      true,
		Widgets:    true,
		Overrides:  true,
		Compositor: true,
		Other:      true,
	}
}

// TreeDigest records a deterministic content snapshot of user-owned files in an overlay directory.
type TreeDigest struct {
	Entries map[string]string
}

// Digest computes a deterministic TreeDigest of draft/, skipping VCS metadata and Core-managed AGENTS.md.
func (s Store) Digest() (TreeDigest, error) {
	var digest TreeDigest
	err := s.withLock(func() error {
		d, err := digestDir(s.Layout.DraftDir())
		if err != nil {
			return err
		}
		digest = d
		return nil
	})
	return digest, err
}

// ActiveDigest computes a TreeDigest of the current active symlink target (or empty if uninitialized).
func (s Store) ActiveDigest() (TreeDigest, error) {
	var digest TreeDigest
	err := s.withLock(func() error {
		target, err := filepath.EvalSymlinks(s.Layout.ActiveLink())
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				digest = TreeDigest{Entries: map[string]string{}}
				return nil
			}
			return err
		}
		d, err := digestDir(target)
		if err != nil {
			return err
		}
		digest = d
		return nil
	})
	return digest, err
}

// LatestSnapshotDigest computes a TreeDigest of the latest kept snapshot (or empty if none).
func (s Store) LatestSnapshotDigest() (TreeDigest, error) {
	var digest TreeDigest
	err := s.withLock(func() error {
		hist, err := s.readHistory()
		if err != nil {
			return err
		}
		if len(hist.Snapshots) == 0 {
			digest = TreeDigest{Entries: map[string]string{}}
			return nil
		}
		snapDir, err := s.snapshotDir(hist.Snapshots[len(hist.Snapshots)-1])
		if err != nil {
			return err
		}
		d, err := digestDir(snapDir)
		if err != nil {
			return err
		}
		digest = d
		return nil
	})
	return digest, err
}

func digestDir(dir string) (TreeDigest, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return TreeDigest{}, err
	}
	entries := make(map[string]string)
	err = filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(absDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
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
		if strings.HasPrefix(d.Name(), ".knit-tmp-") {
			return nil
		}

		slashRel := filepath.ToSlash(rel)
		typ := d.Type()
		switch {
		case typ.IsDir():
			return nil
		case typ&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			entries[slashRel] = "link:" + target
		case typ.IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			entries[slashRel] = hex.EncodeToString(sum[:])
		}
		return nil
	})
	if err != nil {
		return TreeDigest{}, err
	}
	return TreeDigest{Entries: entries}, nil
}

// DiffDigests compares two TreeDigests and classifies added, removed, or modified paths.
func DiffDigests(before, after TreeDigest) OverlayChanges {
	var changes OverlayChanges
	classify := func(rel string) {
		switch {
		case rel == "prefs.json" || strings.HasPrefix(rel, "themes/"):
			changes.Prefs = true
		case strings.HasPrefix(rel, "widgets/"):
			changes.Widgets = true
		case strings.HasPrefix(rel, "overrides/"):
			changes.Overrides = true
		case strings.HasPrefix(rel, "compositor/") || rel == "hypr.lua":
			changes.Compositor = true
		default:
			changes.Other = true
		}
	}

	for rel, afterHash := range after.Entries {
		if beforeHash, ok := before.Entries[rel]; !ok || beforeHash != afterHash {
			classify(rel)
		}
	}
	for rel := range before.Entries {
		if _, ok := after.Entries[rel]; !ok {
			classify(rel)
		}
	}
	return changes
}
