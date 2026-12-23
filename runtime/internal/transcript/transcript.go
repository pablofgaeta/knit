package transcript

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
	"github.com/pablofgaeta/knit/runtime/internal/paths"
)

const (
	DefaultMaxAge          = 30 * 24 * time.Hour
	DefaultMinRetention    = 24 * time.Hour
	DefaultMaxTotalBytes   = int64(100 << 20) // 100 MiB
	DefaultMaxBytesPerFile = int64(10 << 20)  // 10 MiB
	DefaultMaxReplayTurns  = 20

	latestLinkName     = "latest.jsonl"
	attachmentsDirName = "attachments"
	maxSafeStemLen     = 96
)

// Config configures the append-only session transcript store.
type Config struct {
	Dir             string
	MaxAge          time.Duration
	MinRetention    time.Duration
	MaxTotalBytes   int64
	MaxBytesPerFile int64
	Now             func() time.Time
}

// UpdateRecord is a compact, protocol-neutral snapshot of an ACP session update
// with raw JSON and binary/base64 payloads stripped.
type UpdateRecord struct {
	Kind       string `json:"kind"`
	Text       string `json:"text,omitempty"`
	ToolCallID string `json:"toolCallId,omitempty"`
	Title      string `json:"title,omitempty"`
	ToolKind   string `json:"toolKind,omitempty"`
	Status     string `json:"status,omitempty"`
}

// SanitizeUpdate converts an ACP SessionUpdate into a compact UpdateRecord
// without raw JSON or base64 data blobs.
func SanitizeUpdate(u acp.SessionUpdate) *UpdateRecord {
	rec := &UpdateRecord{
		Kind:       u.Kind,
		ToolCallID: u.ToolCallID,
		Title:      u.Title,
		ToolKind:   u.ToolKind,
		Status:     u.Status,
	}
	if u.Content != nil && u.Content.Text != "" {
		rec.Text = u.Content.Text
	}
	return rec
}

// Entry is a single timestamped NDJSON event persisted in a session transcript.
type Entry struct {
	Timestamp  string                 `json:"ts"`
	Type       string                 `json:"type"`
	SessionID  string                 `json:"sessionId,omitempty"`
	PromptText string                 `json:"promptText,omitempty"`
	Images     []string               `json:"images,omitempty"`
	Update     *UpdateRecord          `json:"update,omitempty"`
	RequestID  string                 `json:"requestId,omitempty"`
	ToolKind   string                 `json:"toolKind,omitempty"`
	ToolTitle  string                 `json:"toolTitle,omitempty"`
	Locations  []acp.ToolCallLocation `json:"locations,omitempty"`
	Allowed    *bool                  `json:"allowed,omitempty"`
	OptionID   string                 `json:"optionId,omitempty"`
	Cancelled  bool                   `json:"cancelled,omitempty"`
	Reason     string                 `json:"reason,omitempty"`
	PreviewOK  *bool                  `json:"previewOk,omitempty"`
	Reloaded   *bool                  `json:"reloaded,omitempty"`
	Categories []string               `json:"categories,omitempty"`
	StopReason string                 `json:"stopReason,omitempty"`
	Kind       string                 `json:"kind,omitempty"`
	Recovery   string                 `json:"recovery,omitempty"`
	Error      string                 `json:"error,omitempty"`
}

// ReplayTool matches the tool summary schema rendered by PromptBar.qml.
type ReplayTool struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// ReplayMessage represents a reconstructed conversation message for UI reconnect replay.
type ReplayMessage struct {
	Role   string       `json:"role"`
	Text   string       `json:"text"`
	Images []string     `json:"images,omitempty"`
	Tools  []ReplayTool `json:"tools,omitempty"`
}

// SessionSummary describes a persisted session transcript on disk.
type SessionSummary struct {
	SessionID   string
	File        string
	UpdatedAt   time.Time
	SizeBytes   int64
	PromptCount int
}

// Store persists per-session NDJSON transcripts and sidecar image attachments.
type Store struct {
	cfg Config

	mu        sync.Mutex
	truncated map[string]bool
	tmpSeq    atomic.Uint64
}

// NewStore constructs a transcript Store with default retention limits.
func NewStore(cfg Config) *Store {
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	if cfg.MinRetention <= 0 {
		cfg.MinRetention = DefaultMinRetention
	}
	if cfg.MaxTotalBytes <= 0 {
		cfg.MaxTotalBytes = DefaultMaxTotalBytes
	}
	if cfg.MaxBytesPerFile <= 0 {
		cfg.MaxBytesPerFile = DefaultMaxBytesPerFile
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Store{
		cfg:       cfg,
		truncated: make(map[string]bool),
	}
}

func (s *Store) now() time.Time {
	return s.cfg.Now()
}

// PersistAttachments copies attached image files into a private per-session
// sidecar directory so thumbnails survive tmpfs cleanup and reboots.
// Failures are best-effort per file: the original path is kept in the returned
// slice and any errors are joined and returned.
func (s *Store) PersistAttachments(sessionID string, srcPaths []string) ([]string, error) {
	if len(srcPaths) == 0 {
		return nil, nil
	}
	stem, err := sessionStem(sessionID)
	if err != nil {
		return append([]string(nil), srcPaths...), err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := paths.EnsurePrivateDir(s.cfg.Dir); err != nil {
		return append([]string(nil), srcPaths...), err
	}
	attRoot := filepath.Join(s.cfg.Dir, attachmentsDirName)
	if err := paths.EnsurePrivateDir(attRoot); err != nil {
		return append([]string(nil), srcPaths...), err
	}
	sessAttDir := filepath.Join(attRoot, stem)
	if err := paths.EnsurePrivateDir(sessAttDir); err != nil {
		return append([]string(nil), srcPaths...), err
	}

	absSessAttDir, err := filepath.Abs(sessAttDir)
	if err != nil {
		absSessAttDir = sessAttDir
	}

	out := make([]string, 0, len(srcPaths))
	var errs []error
	for i, src := range srcPaths {
		dst, cErr := s.copyAttachmentLocked(absSessAttDir, src, i)
		if cErr != nil {
			errs = append(errs, fmt.Errorf("persist attachment %s: %w", src, cErr))
			out = append(out, src)
			continue
		}
		out = append(out, dst)
	}
	return out, errors.Join(errs...)
}

func (s *Store) copyAttachmentLocked(absSessAttDir, src string, idx int) (string, error) {
	if strings.TrimSpace(src) == "" {
		return "", errors.New("empty attachment path")
	}

	absSrc, absErr := filepath.Abs(src)
	if absErr == nil {
		if rel, relErr := filepath.Rel(absSessAttDir, absSrc); relErr == nil &&
			rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if info, stErr := os.Lstat(absSrc); stErr == nil && info.Mode().IsRegular() {
				return absSrc, nil
			}
		}
	}

	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer in.Close()

	st, err := in.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("attachment is not a regular file")
	}
	if st.Size() > s.cfg.MaxBytesPerFile {
		return "", fmt.Errorf("attachment exceeds size limit (%d bytes)", s.cfg.MaxBytesPerFile)
	}

	data, err := io.ReadAll(io.LimitReader(in, s.cfg.MaxBytesPerFile+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > s.cfg.MaxBytesPerFile {
		return "", fmt.Errorf("attachment exceeds size limit (%d bytes)", s.cfg.MaxBytesPerFile)
	}

	safeBase := sanitizeAttachmentName(filepath.Base(src))
	seq := s.tmpSeq.Add(1)
	name := fmt.Sprintf("%d-%d-%d-%s", s.now().UTC().UnixNano(), idx, seq, safeBase)
	dst := filepath.Join(absSessAttDir, name)

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := out.Write(data); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return "", err
	}
	return dst, nil
}

// Append writes a single timestamped NDJSON entry to the session's transcript file.
func (s *Store) Append(entry Entry) error {
	filename, err := sessionFilename(entry.SessionID)
	if err != nil {
		return err
	}
	if entry.Timestamp == "" {
		entry.Timestamp = s.now().UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshal transcript entry: %w", err)
	}
	line = append(line, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := paths.EnsurePrivateDir(s.cfg.Dir); err != nil {
		return err
	}

	fullPath := filepath.Join(s.cfg.Dir, filename)
	_, lstatErr := os.Lstat(fullPath)
	created := errors.Is(lstatErr, os.ErrNotExist)

	f, err := openAppendFile(fullPath)
	if err != nil {
		return err
	}

	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}

	if st.Size() >= s.cfg.MaxBytesPerFile || st.Size()+int64(len(line)) > s.cfg.MaxBytesPerFile {
		if !s.truncated[filename] && st.Size() < s.cfg.MaxBytesPerFile+1024 {
			marker, mErr := json.Marshal(Entry{
				Timestamp: entry.Timestamp,
				Type:      "truncated",
				SessionID: entry.SessionID,
				Reason:    "session transcript size limit reached",
			})
			if mErr == nil {
				_, _ = f.Write(append(marker, '\n'))
			}
		}
		s.truncated[filename] = true
		_ = f.Close()
		if created {
			_ = s.updateLatestLinkLocked(filename)
			_ = s.pruneLocked(entry.SessionID)
		}
		return nil
	}

	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	if err := s.updateLatestLinkLocked(filename); err != nil {
		return err
	}
	if created {
		_ = s.pruneLocked(entry.SessionID)
	}
	return nil
}

// Prune enforces the store's age TTL and total disk budget across transcripts
// and sidecar attachments, never deleting the active session or files younger
// than MinRetention during size-based eviction.
func (s *Store) Prune(activeSessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pruneLocked(activeSessionID)
}

type sessionFileInfo struct {
	stem      string
	filename  string
	path      string
	attDir    string
	modTime   time.Time
	totalSize int64
}

func (s *Store) pruneLocked(activeSessionID string) error {
	dirEntries, err := os.ReadDir(s.cfg.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	protectedFile := ""
	protectedStem := ""
	if activeSessionID != "" {
		if fn, err := sessionFilename(activeSessionID); err == nil {
			protectedFile = fn
			protectedStem = strings.TrimSuffix(fn, ".jsonl")
		}
	} else if target, err := s.readLatestTargetLocked(); err == nil {
		protectedFile = target
		protectedStem = strings.TrimSuffix(target, ".jsonl")
	}

	now := s.now()
	var sessions []sessionFileInfo
	for _, de := range dirEntries {
		name := de.Name()
		if !isSessionJSONLName(name) {
			continue
		}
		fullPath := filepath.Join(s.cfg.Dir, name)
		info, err := os.Lstat(fullPath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		stem := strings.TrimSuffix(name, ".jsonl")
		attDir := filepath.Join(s.cfg.Dir, attachmentsDirName, stem)
		sessions = append(sessions, sessionFileInfo{
			stem:      stem,
			filename:  name,
			path:      fullPath,
			attDir:    attDir,
			modTime:   info.ModTime(),
			totalSize: info.Size() + dirRegularBytes(attDir),
		})
	}

	attRoot := filepath.Join(s.cfg.Dir, attachmentsDirName)
	attRootReal := false
	if attInfo, aErr := os.Lstat(attRoot); aErr == nil && attInfo.IsDir() && attInfo.Mode()&os.ModeSymlink == 0 {
		attRootReal = true
	}
	removeAttDir := func(dir string) {
		if !attRootReal {
			return
		}
		if info, lErr := os.Lstat(dir); lErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			_ = os.RemoveAll(dir)
		}
	}

	// Pass 1: Age TTL (MaxAge).
	kept := make([]sessionFileInfo, 0, len(sessions))
	var totalBytes int64
	for _, sf := range sessions {
		if sf.filename != protectedFile && now.Sub(sf.modTime) > s.cfg.MaxAge {
			_ = os.Remove(sf.path)
			removeAttDir(sf.attDir)
			delete(s.truncated, sf.filename)
			continue
		}
		kept = append(kept, sf)
		totalBytes += sf.totalSize
	}

	// Pass 2: Total disk budget (MaxTotalBytes), respecting MinRetention floor.
	if totalBytes > s.cfg.MaxTotalBytes {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.Before(kept[j].modTime)
			}
			return kept[i].filename < kept[j].filename
		})
		remaining := make([]sessionFileInfo, 0, len(kept))
		for _, sf := range kept {
			if totalBytes > s.cfg.MaxTotalBytes &&
				sf.filename != protectedFile &&
				now.Sub(sf.modTime) >= s.cfg.MinRetention {
				_ = os.Remove(sf.path)
				removeAttDir(sf.attDir)
				delete(s.truncated, sf.filename)
				totalBytes -= sf.totalSize
				continue
			}
			remaining = append(remaining, sf)
		}
		kept = remaining
	}

	// Clean up orphaned attachment directories whose transcript no longer exists.
	liveStems := make(map[string]struct{}, len(kept)+1)
	for _, sf := range kept {
		liveStems[sf.stem] = struct{}{}
	}
	if protectedStem != "" {
		liveStems[protectedStem] = struct{}{}
	}
	if attRootReal {
		if attEntries, err := os.ReadDir(attRoot); err == nil {
			for _, de := range attEntries {
				stem := de.Name()
				if _, ok := liveStems[stem]; ok {
					continue
				}
				p := filepath.Join(attRoot, stem)
				info, lErr := os.Lstat(p)
				if lErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
					continue
				}
				if now.Sub(info.ModTime()) >= s.cfg.MinRetention {
					_ = os.RemoveAll(p)
				}
			}
		}
	}

	// Repair latest.jsonl if its target was pruned or missing.
	if target, err := s.readLatestTargetLocked(); err == nil {
		if _, stErr := os.Lstat(filepath.Join(s.cfg.Dir, target)); errors.Is(stErr, os.ErrNotExist) {
			if len(kept) == 0 {
				_ = os.Remove(filepath.Join(s.cfg.Dir, latestLinkName))
			} else {
				newest := kept[0]
				for _, sf := range kept[1:] {
					if sf.modTime.After(newest.modTime) || (sf.modTime.Equal(newest.modTime) && sf.filename > newest.filename) {
						newest = sf
					}
				}
				_ = s.updateLatestLinkLocked(newest.filename)
			}
		}
	}

	return nil
}

// List returns persisted transcript summaries ordered newest-first.
func (s *Store) List() ([]SessionSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dirEntries, err := os.ReadDir(s.cfg.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var out []SessionSummary
	for _, de := range dirEntries {
		name := de.Name()
		if !isSessionJSONLName(name) {
			continue
		}
		fullPath := filepath.Join(s.cfg.Dir, name)
		info, err := os.Lstat(fullPath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		entries, err := readEntriesFile(fullPath)
		if err != nil {
			continue
		}
		stem := strings.TrimSuffix(name, ".jsonl")
		sid := stem
		prompts := 0
		for _, e := range entries {
			if e.SessionID != "" && sid == stem {
				sid = e.SessionID
			}
			if e.Type == "prompt_started" {
				prompts++
			}
		}
		attDir := filepath.Join(s.cfg.Dir, attachmentsDirName, stem)
		out = append(out, SessionSummary{
			SessionID:   sid,
			File:        name,
			UpdatedAt:   info.ModTime(),
			SizeBytes:   info.Size() + dirRegularBytes(attDir),
			PromptCount: prompts,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].File > out[j].File
	})
	return out, nil
}

// ReadSession loads all valid entries for "latest" (or empty selector) or a
// specific session ID / filename stem.
func (s *Store) ReadSession(selector string) ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, err := s.resolveSessionPathLocked(selector)
	if err != nil {
		return nil, err
	}
	return readEntriesFile(path)
}

// ReplayTurns reconstructs the last maxTurns user-initiated turns for the given
// session so UI clients can restore conversation context on reload/reconnect.
func (s *Store) ReplayTurns(sessionID string, maxTurns int) ([]ReplayMessage, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	if maxTurns <= 0 {
		maxTurns = DefaultMaxReplayTurns
	}

	entries, err := s.ReadSession(sessionID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var msgs []ReplayMessage
	ensureAssistant := func() int {
		if len(msgs) == 0 || msgs[len(msgs)-1].Role != "assistant" {
			msgs = append(msgs, ReplayMessage{Role: "assistant"})
		}
		return len(msgs) - 1
	}

	for _, e := range entries {
		switch e.Type {
		case "prompt_started":
			imgs := append([]string(nil), e.Images...)
			msgs = append(msgs, ReplayMessage{
				Role:   "user",
				Text:   e.PromptText,
				Images: imgs,
			})
			msgs = append(msgs, ReplayMessage{Role: "assistant"})

		case "update":
			if e.Update == nil {
				continue
			}
			switch e.Update.Kind {
			case "agent_message_chunk":
				if e.Update.Text != "" {
					idx := ensureAssistant()
					msgs[idx].Text += e.Update.Text
				}
			case "tool_call", "tool_call_update":
				idx := ensureAssistant()
				id := e.Update.ToolCallID
				if id == "" {
					id = fmt.Sprintf("tool-%d", len(msgs[idx].Tools))
				}
				found := false
				for i := range msgs[idx].Tools {
					if msgs[idx].Tools[i].ID == id {
						if e.Update.Title != "" {
							msgs[idx].Tools[i].Title = e.Update.Title
						}
						if e.Update.Status != "" {
							msgs[idx].Tools[i].Status = e.Update.Status
						}
						found = true
						break
					}
				}
				if !found {
					title := e.Update.Title
					if title == "" {
						title = e.Update.ToolKind
					}
					if title == "" {
						title = "Tool call"
					}
					status := e.Update.Status
					if status == "" {
						status = "in_progress"
					}
					msgs[idx].Tools = append(msgs[idx].Tools, ReplayTool{
						ID:     id,
						Title:  title,
						Status: status,
					})
				}
			}

		case "watchdog":
			var notice string
			switch e.Kind {
			case "recovered":
				rec := e.Recovery
				if rec == "" {
					rec = "reverted"
				}
				notice = fmt.Sprintf("Shell recovered (%s). Your draft was preserved for inspection.", rec)
			case "recovery_error":
				rec := e.Recovery
				if rec == "" {
					rec = "unknown error"
				}
				notice = "Shell crash recovery failed: " + rec
			default:
				continue
			}
			msgs = append(msgs, ReplayMessage{
				Role: "system",
				Text: notice,
			})
		}
	}

	if len(msgs) == 0 {
		return nil, nil
	}

	// Keep the last maxTurns user-initiated turns (preserving attached assistant/system messages).
	userIndices := make([]int, 0)
	for i, m := range msgs {
		if m.Role == "user" {
			userIndices = append(userIndices, i)
		}
	}
	if len(userIndices) > maxTurns {
		cut := userIndices[len(userIndices)-maxTurns]
		msgs = append([]ReplayMessage(nil), msgs[cut:]...)
	}
	return msgs, nil
}

// FormatHuman renders a session transcript as a scannable human-readable timeline.
func FormatHuman(entries []Entry, includeThoughts bool) string {
	var b strings.Builder
	var pendingKind string
	var pendingTS string
	var pendingBuf strings.Builder

	flushText := func() {
		if pendingKind == "" {
			return
		}
		text := strings.TrimSpace(pendingBuf.String())
		if text != "" {
			label := "ASSISTANT"
			if pendingKind == "agent_thought_chunk" {
				label = "THOUGHT"
			}
			fmt.Fprintf(&b, "[%s] %s:\n%s\n", formatClock(pendingTS), label, indentLines(text, "  "))
		}
		pendingKind = ""
		pendingTS = ""
		pendingBuf.Reset()
	}

	for _, e := range entries {
		if e.Type == "update" && e.Update != nil &&
			(e.Update.Kind == "agent_message_chunk" || e.Update.Kind == "agent_thought_chunk") {
			if e.Update.Kind == "agent_thought_chunk" && !includeThoughts {
				continue
			}
			if pendingKind != "" && pendingKind != e.Update.Kind {
				flushText()
			}
			if pendingKind == "" {
				pendingKind = e.Update.Kind
				pendingTS = e.Timestamp
			}
			pendingBuf.WriteString(e.Update.Text)
			continue
		}

		flushText()
		ts := formatClock(e.Timestamp)
		switch e.Type {
		case "prompt_started":
			fmt.Fprintf(&b, "[%s] USER: %s\n", ts, e.PromptText)
			for _, img := range e.Images {
				fmt.Fprintf(&b, "  attachment: %s\n", img)
			}
		case "update":
			if e.Update != nil && (e.Update.Kind == "tool_call" || e.Update.Kind == "tool_call_update") {
				status := e.Update.Status
				if status == "" {
					status = "in_progress"
				}
				title := e.Update.Title
				if title == "" {
					title = e.Update.ToolKind
				}
				fmt.Fprintf(&b, "[%s] TOOL [%s]: %s\n", ts, status, title)
			}
		case "policy_decision":
			verdict := "prompt"
			if e.Allowed != nil && *e.Allowed {
				verdict = "allow"
			}
			fmt.Fprintf(&b, "[%s] POLICY %s (%s): %s", ts, verdict, e.ToolKind, e.ToolTitle)
			if e.Reason != "" {
				fmt.Fprintf(&b, " — %s", e.Reason)
			}
			b.WriteByte('\n')
		case "permission_resolved":
			outcome := "selected " + e.OptionID
			if e.Cancelled {
				outcome = "cancelled"
			}
			fmt.Fprintf(&b, "[%s] PERMISSION %s (%s): %s\n", ts, e.RequestID, e.ToolTitle, outcome)
		case "auto_preview":
			ok := e.PreviewOK != nil && *e.PreviewOK
			reloaded := e.Reloaded != nil && *e.Reloaded
			cats := strings.Join(e.Categories, ",")
			if cats == "" {
				cats = "none"
			}
			fmt.Fprintf(&b, "[%s] PREVIEW ok=%t reloaded=%t categories=%s", ts, ok, reloaded, cats)
			if e.Error != "" {
				fmt.Fprintf(&b, " error=%s", e.Error)
			}
			b.WriteByte('\n')
		case "prompt_done":
			fmt.Fprintf(&b, "[%s] DONE stopReason=%s", ts, e.StopReason)
			if e.Error != "" {
				fmt.Fprintf(&b, " error=%s", e.Error)
			}
			b.WriteByte('\n')
		case "watchdog":
			fmt.Fprintf(&b, "[%s] WATCHDOG %s: %s\n", ts, e.Kind, e.Recovery)
		case "truncated":
			fmt.Fprintf(&b, "[%s] TRUNCATED: %s\n", ts, e.Reason)
		}
	}
	flushText()
	return b.String()
}

func (s *Store) resolveSessionPathLocked(selector string) (string, error) {
	sel := strings.TrimSpace(selector)
	if sel == "" || sel == "latest" {
		target, err := s.readLatestTargetLocked()
		if err != nil {
			return "", err
		}
		return filepath.Join(s.cfg.Dir, target), nil
	}

	if fn, err := sessionFilename(sel); err == nil {
		cand := filepath.Join(s.cfg.Dir, fn)
		if info, stErr := os.Lstat(cand); stErr == nil && info.Mode().IsRegular() {
			return cand, nil
		}
	}

	// Fallback: scan regular session files matching filename stem or recorded SessionID.
	dirEntries, err := os.ReadDir(s.cfg.Dir)
	if err != nil {
		return "", err
	}
	for _, de := range dirEntries {
		name := de.Name()
		if !isSessionJSONLName(name) {
			continue
		}
		fullPath := filepath.Join(s.cfg.Dir, name)
		info, lErr := os.Lstat(fullPath)
		if lErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if strings.TrimSuffix(name, ".jsonl") == sel {
			return fullPath, nil
		}
		entries, rErr := readEntriesFile(fullPath)
		if rErr != nil {
			continue
		}
		for _, e := range entries {
			if e.SessionID == sel {
				return fullPath, nil
			}
		}
	}
	return "", fmt.Errorf("transcript %q: %w", sel, os.ErrNotExist)
}

func (s *Store) readLatestTargetLocked() (string, error) {
	linkPath := filepath.Join(s.cfg.Dir, latestLinkName)
	target, err := os.Readlink(linkPath)
	if err != nil {
		return "", err
	}
	if !isSessionJSONLName(target) || filepath.Base(target) != target || strings.Contains(target, "/") {
		return "", fmt.Errorf("invalid latest transcript symlink target %q", target)
	}
	return target, nil
}

func (s *Store) updateLatestLinkLocked(filename string) error {
	if !isSessionJSONLName(filename) {
		return fmt.Errorf("invalid transcript filename %q", filename)
	}
	tmpName := fmt.Sprintf(".%s.tmp-%d-%d", latestLinkName, os.Getpid(), s.tmpSeq.Add(1))
	tmpPath := filepath.Join(s.cfg.Dir, tmpName)
	_ = os.Remove(tmpPath)
	if err := os.Symlink(filename, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(s.cfg.Dir, latestLinkName)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func openAppendFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("transcript path %s is not a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		if err := f.Chmod(0o600); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	return f, nil
}

func readEntriesFile(path string) ([]Entry, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("transcript path %s is not a regular file", path)
	}

	var entries []Entry
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, rErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var e Entry
			if uErr := json.Unmarshal(trimmed, &e); uErr == nil && e.Type != "" {
				entries = append(entries, e)
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			return entries, rErr
		}
	}
	return entries, nil
}

func sessionFilename(sessionID string) (string, error) {
	stem, err := sessionStem(sessionID)
	if err != nil {
		return "", err
	}
	return stem + ".jsonl", nil
}

func sessionStem(sessionID string) (string, error) {
	raw := strings.TrimSpace(sessionID)
	if raw == "" {
		return "", errors.New("sessionId is required")
	}
	if isSafeStem(raw) {
		return raw, nil
	}

	var b strings.Builder
	for i := 0; i < len(raw) && b.Len() < 64; i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	prefix := strings.TrimLeft(b.String(), "_")
	if prefix == "" || prefix == "latest" || prefix == attachmentsDirName {
		prefix = "session"
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + "-" + hex.EncodeToString(sum[:4]), nil
}

func isSafeStem(s string) bool {
	if len(s) == 0 || len(s) > maxSafeStemLen || s == "latest" || s == attachmentsDirName || strings.Contains(s, "..") {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'a' && c0 <= 'z') || (c0 >= 'A' && c0 <= 'Z') || (c0 >= '0' && c0 <= '9')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func isSessionJSONLName(name string) bool {
	if !strings.HasSuffix(name, ".jsonl") || name == latestLinkName || strings.HasPrefix(name, ".") {
		return false
	}
	stem := strings.TrimSuffix(name, ".jsonl")
	return stem != "" && !strings.Contains(stem, "/") && !strings.Contains(stem, "..")
}

func sanitizeAttachmentName(base string) string {
	var b strings.Builder
	for i := 0; i < len(base) && b.Len() < 80; i++ {
		c := base[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	clean := strings.TrimLeft(b.String(), "._")
	if clean == "" {
		return "image"
	}
	return clean
}

func dirRegularBytes(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, de := range entries {
		info, err := os.Lstat(filepath.Join(dir, de.Name()))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		total += info.Size()
	}
	return total
}

func formatClock(raw string) string {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.Local().Format("15:04:05")
	}
	if raw == "" {
		return "--:--:--"
	}
	return raw
}

func indentLines(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}
