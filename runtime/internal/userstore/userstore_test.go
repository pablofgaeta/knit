package userstore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/paths"
)

func TestInitKeepAndUndoLifecycle(t *testing.T) {
	root := t.TempDir()
	layout := paths.Layout{
		DataDir:    filepath.Join(root, "data"),
		StateDir:   filepath.Join(root, "state"),
		RuntimeDir: filepath.Join(root, "run"),
	}

	tick := int64(1000)
	store := Store{
		Layout: layout,
		Now: func() time.Time {
			tick++
			return time.Unix(0, tick)
		},
	}

	ctx := context.Background()
	status, err := store.Init(ctx)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if !status.Initialized || status.HistoryDepth != 1 {
		t.Fatalf("unexpected initial status: %+v", status)
	}
	firstSnap := status.ActiveSnapshot

	// Edit draft and promote via Keep.
	prefsPath := filepath.Join(layout.DraftDir(), "prefs.json")
	updated := `{"schemaVersion":1,"colorScheme":"light"}`
	if err := os.WriteFile(prefsPath, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}

	secondSnap, err := store.Keep(ctx, "switch to light")
	if err != nil {
		t.Fatalf("keep failed: %v", err)
	}
	if secondSnap == firstSnap {
		t.Fatal("expected distinct snapshot IDs")
	}

	activePrefs, err := os.ReadFile(filepath.Join(layout.ActiveLink(), "prefs.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(activePrefs) != updated {
		t.Fatalf("active prefs mismatch: got %s", activePrefs)
	}

	// Undo restores both active symlink and draft content.
	restored, err := store.Undo(ctx)
	if err != nil {
		t.Fatalf("undo failed: %v", err)
	}
	if restored != firstSnap {
		t.Fatalf("got restored %s, want %s", restored, firstSnap)
	}

	draftPrefs, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(draftPrefs) == updated {
		t.Fatal("expected draft prefs to be reverted to initial snapshot")
	}
}
