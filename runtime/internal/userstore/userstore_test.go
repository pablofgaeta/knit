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

func TestKeepPreservesPermissionsAndInternalSymlinksAndRejectsEscape(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	if _, err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}

	scriptPath := filepath.Join(layout.DraftDir(), "widgets", "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	internalLink := filepath.Join(layout.DraftDir(), "widgets", "link.sh")
	if err := os.Symlink("run.sh", internalLink); err != nil {
		t.Fatal(err)
	}

	snapID, err := store.Keep(ctx, "with script and internal symlink")
	if err != nil {
		t.Fatalf("Keep failed: %v", err)
	}

	copiedScript := filepath.Join(layout.SnapshotsDir(), snapID, "widgets", "run.sh")
	info, err := os.Stat(copiedScript)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable bit preserved, got %o", info.Mode().Perm())
	}

	copiedLink := filepath.Join(layout.SnapshotsDir(), snapID, "widgets", "link.sh")
	target, err := os.Readlink(copiedLink)
	if err != nil || target != "run.sh" {
		t.Fatalf("expected preserved symlink -> run.sh, got %q err=%v", target, err)
	}

	// External symlink escaping draft/ must be rejected.
	escapeLink := filepath.Join(layout.DraftDir(), "widgets", "escape")
	if err := os.Symlink("/etc/passwd", escapeLink); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Keep(ctx, "escaping symlink"); err == nil {
		t.Fatal("expected Keep to reject symlink escaping draft/")
	}
}

func TestCorruptHistoryErrorsInsteadOfErasingHistory(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	if _, err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.HistoryFile(), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Keep(ctx, "should fail"); err == nil {
		t.Fatal("expected Keep to fail on corrupt history.json")
	}

	// Corrupt path traversal snapshot ID must also fail.
	if err := os.WriteFile(layout.HistoryFile(), []byte(`{"snapshots":["../draft"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Undo(ctx); err == nil {
		t.Fatal("expected Undo to reject traversal snapshot ID")
	}
}

func TestInitRepairsDanglingActiveSymlink(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	if _, err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := atomicSymlink(filepath.Join(layout.SnapshotsDir(), "missing-snap"), layout.ActiveLink()); err != nil {
		t.Fatal(err)
	}

	st, err := store.Init(ctx)
	if err != nil {
		t.Fatalf("Init failed to repair dangling symlink: %v", err)
	}
	if !st.Initialized {
		t.Fatalf("expected Initialized=true after repair, got %+v", st)
	}
	if _, err := os.Stat(layout.ActiveLink()); err != nil {
		t.Fatalf("expected valid active link after Init repair: %v", err)
	}
}

func TestKeepAndUndoHandleReadOnlyNixStoreModesAndRejectAbsoluteSymlinks(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()

	if _, err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}

	roDir := filepath.Join(layout.DraftDir(), "themes", "readonly")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(roDir, "theme.json")
	if err := os.WriteFile(roFile, []byte(`{"name":"nix"}`), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(roDir, 0o755)
	})

	if _, err := store.Keep(ctx, "keep readonly theme"); err != nil {
		t.Fatalf("Keep failed on read-only Nix-style dir: %v", err)
	}
	if _, err := store.Undo(ctx); err != nil {
		t.Fatalf("Undo failed cleaning read-only dir: %v", err)
	}

	// Absolute symlink pointing inside draft/ must still be rejected so snapshots stay self-contained.
	absLink := filepath.Join(layout.DraftDir(), "widgets", "abs.json")
	if err := os.Symlink(filepath.Join(layout.DraftDir(), "prefs.json"), absLink); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Keep(ctx, "abs symlink"); err == nil {
		t.Fatal("expected Keep to reject absolute symlink")
	}
}
