package userstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/paths"
)

func newTestStore(t *testing.T) (Store, paths.Layout) {
	t.Helper()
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
	return store, layout
}

func readOverlayFile(t *testing.T, layout paths.Layout) OverlayStatus {
	t.Helper()
	data, err := os.ReadFile(layout.OverlayStatusFile())
	if err != nil {
		t.Fatalf("read overlay status: %v", err)
	}
	var o OverlayStatus
	if err := json.Unmarshal(data, &o); err != nil {
		t.Fatalf("parse overlay status: %v", err)
	}
	return o
}

func TestInitKeepAndUndoLifecycle(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	status, err := store.Init(ctx)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if !status.Initialized || status.HistoryDepth != 1 || status.Previewing {
		t.Fatalf("unexpected initial status: %+v", status)
	}
	firstSnap := status.ActiveSnapshot

	for _, sub := range []string{"widgets", "themes", "overrides"} {
		if info, err := os.Stat(filepath.Join(layout.DraftDir(), sub)); err != nil || !info.IsDir() {
			t.Fatalf("expected draft/%s directory", sub)
		}
	}

	overlay := readOverlayFile(t, layout)
	if overlay.Previewing || overlay.ActiveSnapshot != firstSnap {
		t.Fatalf("unexpected initial overlay.json: %+v", overlay)
	}

	// Edit draft and promote via Keep.
	prefsPath := filepath.Join(layout.DraftDir(), "prefs.json")
	updated := `{"schemaVersion":1,"userWidgets":["clock"]}`
	if err := os.WriteFile(prefsPath, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}

	secondSnap, err := store.Keep(ctx, "add clock widget")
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

func TestPreviewAndUndoRestoresSnapshot(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	initStatus, err := store.Init(ctx)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}

	widgetPath := filepath.Join(layout.DraftDir(), "widgets", "hello.qml")
	if err := os.WriteFile(widgetPath, []byte("Item {}"), 0o644); err != nil {
		t.Fatal(err)
	}

	previewStatus, err := store.Preview(ctx)
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	if !previewStatus.Previewing {
		t.Fatalf("expected Previewing=true, got %+v", previewStatus)
	}
	if filepath.Clean(previewStatus.ActiveTarget) != filepath.Clean(layout.DraftDir()) {
		t.Fatalf("expected active symlink -> draft, got %q", previewStatus.ActiveTarget)
	}
	if previewStatus.ActiveSnapshot != initStatus.ActiveSnapshot {
		t.Fatalf("expected ActiveSnapshot=%s, got %s", initStatus.ActiveSnapshot, previewStatus.ActiveSnapshot)
	}
	if overlay := readOverlayFile(t, layout); !overlay.Previewing {
		t.Fatalf("expected overlay.json previewing=true, got %+v", overlay)
	}

	// Undo while previewing restores the latest kept snapshot and resets draft/.
	restored, err := store.Undo(ctx)
	if err != nil {
		t.Fatalf("undo from preview failed: %v", err)
	}
	if restored != initStatus.ActiveSnapshot {
		t.Fatalf("got restored %s, want %s", restored, initStatus.ActiveSnapshot)
	}
	if _, err := os.Stat(widgetPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected draft widget to be removed on undo, got err=%v", err)
	}

	afterUndo, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	if afterUndo.Previewing || afterUndo.HistoryDepth != 1 {
		t.Fatalf("unexpected status after preview undo: %+v", afterUndo)
	}
}

func TestPreviewThenKeepPromotesDraft(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	if _, err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Preview(ctx); err != nil {
		t.Fatal(err)
	}

	widgetPath := filepath.Join(layout.DraftDir(), "widgets", "badge.qml")
	if err := os.WriteFile(widgetPath, []byte("Item {}"), 0o644); err != nil {
		t.Fatal(err)
	}

	snapID, err := store.Keep(ctx, "promote preview")
	if err != nil {
		t.Fatalf("keep failed: %v", err)
	}

	st, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	if st.Previewing || st.ActiveSnapshot != snapID || st.HistoryDepth != 2 {
		t.Fatalf("unexpected status after keep: %+v", st)
	}
	if overlay := readOverlayFile(t, layout); overlay.Previewing || overlay.ActiveSnapshot != snapID {
		t.Fatalf("unexpected overlay.json after keep: %+v", overlay)
	}
}

func TestRecoverRevertsPreviewPreservingDraft(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	initStatus, err := store.Init(ctx)
	if err != nil {
		t.Fatal(err)
	}

	brokenPath := filepath.Join(layout.DraftDir(), "widgets", "broken.qml")
	if err := os.WriteFile(brokenPath, []byte("INVALID QML {{{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Preview(ctx); err != nil {
		t.Fatal(err)
	}

	res, err := store.Recover(ctx, "crash loop: invalid QML")
	if err != nil {
		t.Fatalf("recover failed: %v", err)
	}
	if res.Action != "reverted-preview" || res.RestoredSnapshot != initStatus.ActiveSnapshot || !res.DraftPreserved {
		t.Fatalf("unexpected recovery result: %+v", res)
	}

	// Broken draft must remain on disk for inspection/fixing.
	if _, err := os.Stat(brokenPath); err != nil {
		t.Fatalf("expected broken draft to be preserved, got %v", err)
	}

	st, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	if st.Previewing || st.LastRecovery != "crash loop: invalid QML" {
		t.Fatalf("unexpected status after recovery: %+v", st)
	}
}

func TestRecoverRollsBackBadSnapshotAndErrorsAtBase(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	initStatus, err := store.Init(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(layout.DraftDir(), "widgets", "bad.qml"), []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Keep(ctx, "bad snapshot"); err != nil {
		t.Fatal(err)
	}

	res, err := store.Recover(ctx, "snapshot crash loop")
	if err != nil {
		t.Fatalf("recover failed: %v", err)
	}
	if res.Action != "rolled-back-snapshot" || res.RestoredSnapshot != initStatus.ActiveSnapshot || !res.DraftPreserved {
		t.Fatalf("unexpected recovery result: %+v", res)
	}

	// Recovering again at the base snapshot must report ErrNothingToRecover.
	if _, err := store.Recover(ctx, "still crashing"); !errors.Is(err, ErrNothingToRecover) {
		t.Fatalf("expected ErrNothingToRecover, got %v", err)
	}
}
