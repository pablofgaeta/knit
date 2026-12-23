package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
)

func TestAppendPermissionsLatestSymlinkAndRejectsTargetSymlink(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcripts")
	store := NewStore(Config{Dir: dir})

	if err := store.Append(Entry{
		Type:       "prompt_started",
		SessionID:  "sess-1",
		PromptText: "hello",
	}); err != nil {
		t.Fatalf("Append failed: %v", err)
	}

	dirInfo, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %o, want 0700", dirInfo.Mode().Perm())
	}

	filePath := filepath.Join(dir, "sess-1.jsonl")
	fileInfo, err := os.Lstat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if !fileInfo.Mode().IsRegular() || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, want regular 0600", fileInfo.Mode())
	}

	target, err := os.Readlink(filepath.Join(dir, latestLinkName))
	if err != nil {
		t.Fatal(err)
	}
	if target != "sess-1.jsonl" {
		t.Fatalf("latest.jsonl -> %q, want sess-1.jsonl", target)
	}

	// Pre-existing symlink target must be rejected via O_NOFOLLOW.
	decoy := filepath.Join(t.TempDir(), "decoy.jsonl")
	if err := os.Symlink(decoy, filepath.Join(dir, "evil.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(Entry{Type: "prompt_started", SessionID: "evil", PromptText: "nope"}); err == nil {
		t.Fatal("expected Append to reject symlink target")
	}
	if _, err := os.Stat(decoy); !os.IsNotExist(err) {
		t.Fatalf("decoy file should not be created through symlink")
	}
}

func TestSessionSanitizationPreventsTraversalAndCollisions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcripts")
	store := NewStore(Config{Dir: dir})

	ids := []string{"../escape", "a..b", "foo/..bar", "a/b", "a_b", "latest", "attachments", "with spaces"}
	seen := make(map[string]string)
	for _, id := range ids {
		fn, err := sessionFilename(id)
		if err != nil {
			t.Fatalf("sessionFilename(%q): %v", id, err)
		}
		if strings.Contains(fn, "/") || strings.Contains(fn, "..") || fn == latestLinkName {
			t.Fatalf("unsafe filename %q for %q", fn, id)
		}
		if prev, exists := seen[fn]; exists {
			t.Fatalf("collision between %q and %q -> %q", prev, id, fn)
		}
		seen[fn] = id

		if err := store.Append(Entry{Type: "prompt_started", SessionID: id, PromptText: "hi " + id}); err != nil {
			t.Fatalf("Append(%q): %v", id, err)
		}
		entries, err := store.ReadSession(id)
		if err != nil || len(entries) != 1 || entries[0].SessionID != id {
			t.Fatalf("ReadSession(%q) = %v, %v", id, entries, err)
		}
	}
}

func TestSanitizeUpdateStripsRawAndBase64Data(t *testing.T) {
	u := acp.SessionUpdate{
		SessionID: "s1",
		Kind:      "agent_message_chunk",
		Content: &acp.ContentBlock{
			Type:     "image",
			Text:     "caption",
			MimeType: "image/png",
			Data:     "AAAA_BASE64_BLOB",
		},
		Raw: json.RawMessage(`{"huge":"raw"}`),
	}
	rec := SanitizeUpdate(u)
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "BASE64") || strings.Contains(string(raw), "huge") {
		t.Fatalf("sanitized update leaked raw/base64: %s", raw)
	}
	if rec.Text != "caption" || rec.Kind != "agent_message_chunk" {
		t.Fatalf("unexpected sanitized update: %+v", rec)
	}
}

func TestPersistAttachmentsCopiesPrivatelyAndIsIdempotent(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "transcripts")
	store := NewStore(Config{Dir: dir, MaxBytesPerFile: 1024})

	src := filepath.Join(root, "clip-123.png")
	payload := []byte("png-bytes-12345")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	persisted, err := store.PersistAttachments("sess-img", []string{src})
	if err != nil {
		t.Fatalf("PersistAttachments failed: %v", err)
	}
	if len(persisted) != 1 || persisted[0] == src {
		t.Fatalf("expected persisted copy path, got %v", persisted)
	}
	if !strings.HasSuffix(persisted[0], ".png") {
		t.Fatalf("expected .png suffix, got %q", persisted[0])
	}
	info, err := os.Lstat(persisted[0])
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("attachment mode = %v, want regular 0600", info.Mode())
	}

	// Deleting original tmpfs clip must not affect persisted copy.
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	gotBytes, err := os.ReadFile(persisted[0])
	if err != nil || string(gotBytes) != string(payload) {
		t.Fatalf("persisted bytes = %q, err=%v", gotBytes, err)
	}

	// Re-persisting an already-persisted path in the same session does not duplicate it.
	again, err := store.PersistAttachments("sess-img", persisted)
	if err != nil || len(again) != 1 || again[0] != persisted[0] {
		t.Fatalf("expected idempotent path %v, got %v (err=%v)", persisted, again, err)
	}

	// Oversize attachment falls back to source path and returns an error.
	big := filepath.Join(root, "big.png")
	if err := os.WriteFile(big, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback, err := store.PersistAttachments("sess-img", []string{big})
	if err == nil {
		t.Fatal("expected error for oversize attachment")
	}
	if len(fallback) != 1 || fallback[0] != big {
		t.Fatalf("expected fallback to original path, got %v", fallback)
	}

	// Non-regular files (directory and FIFO) must be rejected immediately without blocking.
	subDir := filepath.Join(root, "adir")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PersistAttachments("sess-img", []string{subDir}); err == nil {
		t.Fatal("expected error for directory attachment")
	}

	fifoPath := filepath.Join(root, "pipe.png")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PersistAttachments("sess-img", []string{fifoPath}); err == nil {
		t.Fatal("expected error for FIFO attachment")
	}
}

func TestPruneEnforcesMaxAgeDiskBudgetMinRetentionAndAttachments(t *testing.T) {
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "transcripts")
	store := NewStore(Config{
		Dir:             dir,
		MaxAge:          30 * 24 * time.Hour,
		MinRetention:    24 * time.Hour,
		MaxTotalBytes:   1500,
		MaxBytesPerFile: 10 << 20,
		Now:             func() time.Time { return now },
	})

	seedSession := func(id string, age time.Duration, attSize int) {
		t.Helper()
		var imgs []string
		if attSize > 0 {
			tmpImg := filepath.Join(t.TempDir(), id+".png")
			if err := os.WriteFile(tmpImg, make([]byte, attSize), 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			imgs, err = store.PersistAttachments(id, []string{tmpImg})
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Append(Entry{
			Type:       "prompt_started",
			SessionID:  id,
			PromptText: strings.Repeat("x", 200),
			Images:     imgs,
		}); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(-age)
		_ = os.Chtimes(filepath.Join(dir, id+".jsonl"), ts, ts)
	}

	// 1. Expired (>30d) session with attachment: must be pruned by TTL.
	seedSession("expired", 31*24*time.Hour, 400)
	// 2. Old (>24h, <30d) session with large attachment: must be pruned by MaxTotalBytes.
	seedSession("old-big", 5*24*time.Hour, 1000)
	// 3. Recent (<24h) session: protected by MinRetention floor even if over budget.
	seedSession("recent", 2*time.Hour, 800)
	// 4. Active session: always protected.
	seedSession("active", 40*24*time.Hour, 400)

	// Orphaned old attachment dir must also be cleaned up.
	orphanDir := filepath.Join(dir, attachmentsDirName, "orphan-sess")
	if err := os.MkdirAll(orphanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldTS := now.Add(-48 * time.Hour)
	_ = os.Chtimes(orphanDir, oldTS, oldTS)

	if err := store.Prune("active"); err != nil {
		t.Fatalf("Prune failed: %v", err)
	}

	mustNotExist := []string{
		filepath.Join(dir, "expired.jsonl"),
		filepath.Join(dir, attachmentsDirName, "expired"),
		filepath.Join(dir, "old-big.jsonl"),
		filepath.Join(dir, attachmentsDirName, "old-big"),
		orphanDir,
	}
	for _, p := range mustNotExist {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s to be pruned, stat err=%v", p, err)
		}
	}

	mustExist := []string{
		filepath.Join(dir, "recent.jsonl"),
		filepath.Join(dir, attachmentsDirName, "recent"),
		filepath.Join(dir, "active.jsonl"),
		filepath.Join(dir, attachmentsDirName, "active"),
	}
	for _, p := range mustExist {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("expected %s to be preserved, err=%v", p, err)
		}
	}
}

func TestPerFileCapWritesSingleTruncatedMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcripts")
	store := NewStore(Config{
		Dir:             dir,
		MaxBytesPerFile: 300,
	})

	for i := 0; i < 10; i++ {
		if err := store.Append(Entry{
			Type:      "update",
			SessionID: "cap-sess",
			Update:    &UpdateRecord{Kind: "agent_message_chunk", Text: strings.Repeat("a", 80)},
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	entries, err := store.ReadSession("cap-sess")
	if err != nil {
		t.Fatal(err)
	}
	truncCount := 0
	for _, e := range entries {
		if e.Type == "truncated" {
			truncCount++
		}
	}
	if truncCount != 1 {
		t.Fatalf("got %d truncated markers, want 1 (entries=%d)", truncCount, len(entries))
	}
}

func TestReadSessionToleratesCorruptTailAndLargeLines(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcripts")
	store := NewStore(Config{Dir: dir})

	largeText := strings.Repeat("z", 80*1024) // > 64 KiB bufio.Scanner default limit
	if err := store.Append(Entry{
		Type:       "prompt_started",
		SessionID:  "bigline",
		PromptText: largeText,
	}); err != nil {
		t.Fatal(err)
	}

	// Append a truncated/corrupt trailing line simulating crash mid-write.
	f, err := os.OpenFile(filepath.Join(dir, "bigline.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"update","broken":`)
	_ = f.Close()

	entries, err := store.ReadSession("latest")
	if err != nil {
		t.Fatalf("ReadSession failed: %v", err)
	}
	if len(entries) != 1 || len(entries[0].PromptText) != len(largeText) {
		t.Fatalf("got %d entries (len=%d), want 1 with %d chars", len(entries), len(entries[0].PromptText), len(largeText))
	}
}

func TestReplayTurnsCoalescesDeduplicatesAndBounds(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcripts")
	store := NewStore(Config{Dir: dir})

	events := []Entry{
		{Type: "prompt_started", SessionID: "s1", PromptText: "turn 1"},
		{Type: "update", SessionID: "s1", Update: &UpdateRecord{Kind: "agent_message_chunk", Text: "old answer"}},
		{Type: "prompt_done", SessionID: "s1", StopReason: "end_turn"},

		{Type: "prompt_started", SessionID: "s1", PromptText: "turn 2", Images: []string{"/tmp/p.png"}},
		{Type: "update", SessionID: "s1", Update: &UpdateRecord{Kind: "agent_thought_chunk", Text: "secret thought"}},
		{Type: "update", SessionID: "s1", Update: &UpdateRecord{Kind: "tool_call", ToolCallID: "t1", Title: "Read file", Status: "in_progress"}},
		{Type: "update", SessionID: "s1", Update: &UpdateRecord{Kind: "tool_call_update", ToolCallID: "t1", Status: "completed"}},
		{Type: "update", SessionID: "s1", Update: &UpdateRecord{Kind: "agent_message_chunk", Text: "Hello "}},
		{Type: "update", SessionID: "s1", Update: &UpdateRecord{Kind: "agent_message_chunk", Text: "world"}},
		{Type: "prompt_done", SessionID: "s1", StopReason: "end_turn"},
		{Type: "watchdog", SessionID: "s1", Kind: "recovered", Recovery: "reverted -> snap-1"},
	}
	for _, e := range events {
		if err := store.Append(e); err != nil {
			t.Fatal(err)
		}
	}

	msgs, err := store.ReplayTurns("s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 {
		t.Fatalf("got %d replay messages, want 3: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Text != "turn 2" || len(msgs[0].Images) != 1 || msgs[0].Images[0] != "/tmp/p.png" {
		t.Fatalf("unexpected user message: %+v", msgs[0])
	}
	if msgs[1].Role != "assistant" || msgs[1].Text != "Hello world" || len(msgs[1].Tools) != 1 || msgs[1].Tools[0].Status != "completed" {
		t.Fatalf("unexpected assistant message: %+v", msgs[1])
	}
	if msgs[2].Role != "system" || !strings.Contains(msgs[2].Text, "reverted -> snap-1") {
		t.Fatalf("unexpected system message: %+v", msgs[2])
	}
}

func TestListAndFormatHuman(t *testing.T) {
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "transcripts")
	store := NewStore(Config{Dir: dir, Now: func() time.Time { return now }})

	allow := true
	ok := true
	entries := []Entry{
		{Timestamp: now.Format(time.RFC3339Nano), Type: "prompt_started", SessionID: "s-fmt", PromptText: "fix theme", Images: []string{"/tmp/a.png"}},
		{Timestamp: now.Format(time.RFC3339Nano), Type: "update", SessionID: "s-fmt", Update: &UpdateRecord{Kind: "agent_thought_chunk", Text: "hmm"}},
		{Timestamp: now.Format(time.RFC3339Nano), Type: "policy_decision", SessionID: "s-fmt", ToolKind: "edit", ToolTitle: "Edit draft", Allowed: &allow, Reason: "within draft"},
		{Timestamp: now.Format(time.RFC3339Nano), Type: "update", SessionID: "s-fmt", Update: &UpdateRecord{Kind: "agent_message_chunk", Text: "All "}},
		{Timestamp: now.Format(time.RFC3339Nano), Type: "update", SessionID: "s-fmt", Update: &UpdateRecord{Kind: "agent_message_chunk", Text: "set."}},
		{Timestamp: now.Format(time.RFC3339Nano), Type: "auto_preview", SessionID: "s-fmt", PreviewOK: &ok, Reloaded: &ok, Categories: []string{"prefs"}},
		{Timestamp: now.Format(time.RFC3339Nano), Type: "prompt_done", SessionID: "s-fmt", StopReason: "end_turn"},
	}
	for _, e := range entries {
		if err := store.Append(e); err != nil {
			t.Fatal(err)
		}
	}

	summaries, err := store.List()
	if err != nil || len(summaries) != 1 || summaries[0].SessionID != "s-fmt" || summaries[0].PromptCount != 1 {
		t.Fatalf("List() = %+v, err=%v", summaries, err)
	}

	noThoughts := FormatHuman(entries, false)
	if strings.Contains(noThoughts, "THOUGHT:") || !strings.Contains(noThoughts, "All set.") || !strings.Contains(noThoughts, "POLICY allow (edit)") || !strings.Contains(noThoughts, "PREVIEW ok=true") {
		t.Fatalf("unexpected FormatHuman(false):\n%s", noThoughts)
	}
	withThoughts := FormatHuman(entries, true)
	if !strings.Contains(withThoughts, "THOUGHT:") || !strings.Contains(withThoughts, "hmm") {
		t.Fatalf("unexpected FormatHuman(true):\n%s", withThoughts)
	}
}
