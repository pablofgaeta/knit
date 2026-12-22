package userstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderAgentsMDConditionalBackends(t *testing.T) {
	t.Parallel()

	full := RenderAgentsMD(ContextSpec{
		Compositor: "hyprland",
		Shell:      "quickshell",
		FlakePath:  "/home/u/nixfiles",
		ShellDir:   "/nix/store/abc-shell",
		DraftDir:   "/home/u/.local/share/knit/draft",
	})
	for _, want := range []string{
		"Assistant Behavior",
		"/home/u/nixfiles",
		"/nix/store/abc-shell",
		"Quickshell QML Surface",
		"setTheme light|dark",
		"reloadWidgets",
		"Hyprland Lua Overrides",
		"compositor/hypr.lua",
		"flatpak --user",
	} {
		if !strings.Contains(full, want) {
			t.Fatalf("expected full AGENTS.md to contain %q", want)
		}
	}

	minimal := RenderAgentsMD(ContextSpec{
		Compositor: "none",
		Shell:      "none",
	})
	if strings.Contains(minimal, "Quickshell QML Surface") || strings.Contains(minimal, "setTheme light|dark") {
		t.Fatal("expected shell=none AGENTS.md to omit Quickshell section and IPC methods")
	}
	if strings.Contains(minimal, "Hyprland Lua Overrides") {
		t.Fatal("expected compositor=none AGENTS.md to omit Hyprland section")
	}
	if !strings.Contains(minimal, "no host `flakePath` is configured") {
		t.Fatal("expected unset flakePath guidance")
	}
}

func TestAgentsMDExcludedFromSnapshotsUndoAndDigest(t *testing.T) {
	store, layout := newTestStore(t)
	store.Context = &ContextSpec{
		Compositor: "hyprland",
		Shell:      "quickshell",
		FlakePath:  "/home/u/nixfiles",
	}
	ctx := context.Background()

	status, err := store.Init(ctx)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}

	// compositor/ dir, .gitignore, and AGENTS.md exist in draft/.
	if info, err := os.Stat(filepath.Join(layout.DraftDir(), "compositor")); err != nil || !info.IsDir() {
		t.Fatalf("expected draft/compositor directory: %v", err)
	}
	gitignore, err := os.ReadFile(filepath.Join(layout.DraftDir(), ".gitignore"))
	if err != nil || !strings.Contains(string(gitignore), "AGENTS.md") {
		t.Fatalf("expected AGENTS.md in .gitignore, got %q (err=%v)", gitignore, err)
	}
	agentsPath := filepath.Join(layout.DraftDir(), "AGENTS.md")
	if _, err := os.Stat(agentsPath); err != nil {
		t.Fatalf("expected draft/AGENTS.md: %v", err)
	}

	// Snapshot must NOT contain AGENTS.md.
	snapAgents := filepath.Join(layout.SnapshotsDir(), status.ActiveSnapshot, "AGENTS.md")
	if _, err := os.Stat(snapAgents); !os.IsNotExist(err) {
		t.Fatalf("expected AGENTS.md excluded from snapshot, got err=%v", err)
	}

	// Digest ignores changes to AGENTS.md.
	before, err := store.Digest()
	if err != nil {
		t.Fatalf("digest before: %v", err)
	}
	if err := store.SyncContext(ContextSpec{Compositor: "none", Shell: "none", FlakePath: "/updated"}); err != nil {
		t.Fatalf("sync context: %v", err)
	}
	after, err := store.Digest()
	if err != nil {
		t.Fatalf("digest after: %v", err)
	}
	if diff := DiffDigests(before, after); diff.Any() {
		t.Fatalf("expected AGENTS.md update to produce empty diff, got %+v", diff)
	}

	// Preview + Undo preserves updated AGENTS.md.
	if err := os.WriteFile(filepath.Join(layout.DraftDir(), "prefs.json"), []byte(`{"schemaVersion":1,"userWidgets":["a"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Preview(ctx); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := store.Undo(ctx); err != nil {
		t.Fatalf("undo: %v", err)
	}
	agentsAfterUndo, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("expected AGENTS.md preserved after undo: %v", err)
	}
	if !strings.Contains(string(agentsAfterUndo), "/updated") {
		t.Fatalf("expected updated AGENTS.md preserved after undo, got:\n%s", agentsAfterUndo)
	}

	// Undo to a legacy snapshot lacking .gitignore must still restore .gitignore ignoring AGENTS.md.
	if err := os.Remove(filepath.Join(layout.SnapshotsDir(), status.ActiveSnapshot, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Preview(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Undo(ctx); err != nil {
		t.Fatal(err)
	}
	gitignoreAfterUndo, err := os.ReadFile(filepath.Join(layout.DraftDir(), ".gitignore"))
	if err != nil || !strings.Contains(string(gitignoreAfterUndo), "AGENTS.md") {
		t.Fatalf("expected .gitignore restored with AGENTS.md after legacy undo, got %q (err=%v)", gitignoreAfterUndo, err)
	}
}

func TestRegularGitFileDoesNotAbortDigestOrKeep(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()
	if _, err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate a regular .git file (as in git worktrees/submodules) which sorts before prefs.json/widgets/.
	if err := os.WriteFile(filepath.Join(layout.DraftDir(), ".git"), []byte("gitdir: /tmp/somewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout.DraftDir(), "widgets", "A.qml"), []byte("import QtQuick\nItem {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	digest, err := store.Digest()
	if err != nil {
		t.Fatalf("digest failed: %v", err)
	}
	if _, ok := digest.Entries["prefs.json"]; !ok {
		t.Fatalf("expected prefs.json in digest despite regular .git file, got %v", digest.Entries)
	}
	if _, ok := digest.Entries["widgets/A.qml"]; !ok {
		t.Fatalf("expected widgets/A.qml in digest despite regular .git file, got %v", digest.Entries)
	}

	snapID, err := store.Keep(ctx, "with regular .git file")
	if err != nil {
		t.Fatalf("keep failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(layout.SnapshotsDir(), snapID, "widgets", "A.qml")); err != nil {
		t.Fatalf("expected widgets/A.qml in snapshot despite regular .git file: %v", err)
	}
}

func TestActiveAndLatestSnapshotDigestDiffForCompositorOnly(t *testing.T) {
	store, layout := newTestStore(t)
	ctx := context.Background()
	if _, err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}

	before, err := store.ActiveDigest()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout.DraftDir(), "compositor", "hypr.lua"), []byte("-- bind\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Preview(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := store.ActiveDigest()
	if err != nil {
		t.Fatal(err)
	}
	diff := DiffDigests(before, after)
	if diff != (OverlayChanges{Compositor: true}) {
		t.Fatalf("expected Compositor-only diff, got %+v", diff)
	}

	snapDigest, err := store.LatestSnapshotDigest()
	if err != nil {
		t.Fatal(err)
	}
	if DiffDigests(snapDigest, after) != (OverlayChanges{Compositor: true}) {
		t.Fatalf("expected LatestSnapshotDigest vs ActiveDigest to report Compositor-only diff")
	}
}

func TestDiffDigestsClassifiesCategories(t *testing.T) {
	t.Parallel()

	base := TreeDigest{Entries: map[string]string{
		"prefs.json":          "h1",
		"widgets/Clock.qml":   "h2",
		"compositor/hypr.lua": "h3",
	}}

	cases := []struct {
		name string
		next TreeDigest
		want OverlayChanges
	}{
		{
			name: "no change",
			next: TreeDigest{Entries: map[string]string{
				"prefs.json":          "h1",
				"widgets/Clock.qml":   "h2",
				"compositor/hypr.lua": "h3",
			}},
			want: OverlayChanges{},
		},
		{
			name: "prefs and themes",
			next: TreeDigest{Entries: map[string]string{
				"prefs.json":          "h1-mod",
				"themes/warm.json":    "h4",
				"widgets/Clock.qml":   "h2",
				"compositor/hypr.lua": "h3",
			}},
			want: OverlayChanges{Prefs: true},
		},
		{
			name: "widget edit",
			next: TreeDigest{Entries: map[string]string{
				"prefs.json":          "h1",
				"widgets/Clock.qml":   "h2-mod",
				"compositor/hypr.lua": "h3",
			}},
			want: OverlayChanges{Widgets: true},
		},
		{
			name: "override added",
			next: TreeDigest{Entries: map[string]string{
				"prefs.json":          "h1",
				"widgets/Clock.qml":   "h2",
				"overrides/Bar.qml":   "h5",
				"compositor/hypr.lua": "h3",
			}},
			want: OverlayChanges{Overrides: true},
		},
		{
			name: "compositor removed and legacy hypr.lua added",
			next: TreeDigest{Entries: map[string]string{
				"prefs.json":        "h1",
				"widgets/Clock.qml": "h2",
				"hypr.lua":          "h6",
			}},
			want: OverlayChanges{Compositor: true},
		},
		{
			name: "other file added",
			next: TreeDigest{Entries: map[string]string{
				"prefs.json":          "h1",
				"widgets/Clock.qml":   "h2",
				"compositor/hypr.lua": "h3",
				"notes.txt":           "h7",
			}},
			want: OverlayChanges{Other: true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DiffDigests(base, tc.next)
			if got != tc.want {
				t.Fatalf("DiffDigests() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
