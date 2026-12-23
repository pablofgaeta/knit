package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
	"github.com/pablofgaeta/knit/runtime/internal/config"
	"github.com/pablofgaeta/knit/runtime/internal/daemon"
	"github.com/pablofgaeta/knit/runtime/internal/execx"
	"github.com/pablofgaeta/knit/runtime/internal/paths"
	"github.com/pablofgaeta/knit/runtime/internal/theme"
	"github.com/pablofgaeta/knit/runtime/internal/transcript"
)

func TestPromptTerminalPermissionConcurrentSerialization(t *testing.T) {
	t.Parallel()

	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	reader := newLinePromptReader(pr)
	defer reader.Close()
	var stderr bytes.Buffer
	opts := []acp.PermissionOption{
		{OptionID: "allow-once", Name: "Allow once"},
		{OptionID: "allow-always", Name: "Allow always"},
	}

	type result struct {
		optID     string
		cancelled bool
	}
	results := make(chan result, 2)

	var wg sync.WaitGroup
	wg.Add(2)
	for i := range 2 {
		go func(idx int) {
			defer wg.Done()
			tc := &acp.PermissionToolCall{Title: "tool"}
			optID, cancelled := promptTerminalPermission(context.Background(), reader, &stderr, tc, opts)
			results <- result{optID: optID, cancelled: cancelled}
		}(i)
	}

	if _, err := io.WriteString(pw, "1\n2\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}

	wg.Wait()
	close(results)

	got := make(map[string]bool)
	for r := range results {
		if r.cancelled {
			t.Fatalf("expected non-cancelled result, got cancelled")
		}
		got[r.optID] = true
	}
	if !got["allow-once"] || !got["allow-always"] {
		t.Fatalf("expected both options selected, got %v", got)
	}

	// Each prompt should appear twice without interleaving.
	if strings.Count(stderr.String(), "Choose option number (or Enter to cancel): ") != 2 {
		t.Fatalf("expected 2 complete prompts, got stderr:\n%s", stderr.String())
	}
}

func TestAskViaDaemonUnblocksOnExternalPermissionResolution(t *testing.T) {
	t.Parallel()

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	stdinR, stdinW := io.Pipe()
	defer stdinR.Close()
	defer stdinW.Close()

	var stdout, stderr bytes.Buffer
	serverCmds := make(chan daemon.Command, 4)

	go func() {
		defer close(serverCmds)
		r := bufio.NewReader(serverConn)
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var cmd daemon.Command
		if err := json.Unmarshal(line, &cmd); err == nil {
			serverCmds <- cmd
		}

		writeEv := func(ev daemon.Event) {
			b, _ := json.Marshal(ev)
			_, _ = serverConn.Write(append(b, '\n'))
		}

		// Broadcast a permission request, then simulate PromptBar resolving it externally.
		writeEv(daemon.Event{
			Type:      "permission_request",
			RequestID: "perm-1",
			ToolCall:  &acp.PermissionToolCall{Title: "edit theme"},
			Options:   []acp.PermissionOption{{OptionID: "allow", Name: "Allow"}},
		})
		time.Sleep(25 * time.Millisecond)
		writeEv(daemon.Event{
			Type:               "state",
			Busy:               true,
			PendingPermissions: nil,
		})
		writeEv(daemon.Event{
			Type: "prompt_done",
		})

		// Capture any unexpected extra command until client closes.
		for {
			extra, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var c daemon.Command
			if json.Unmarshal(extra, &c) == nil {
				serverCmds <- c
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := askViaDaemonIO(ctx, clientConn, stdinR, &stdout, &stderr, "make bar taller", nil); err != nil {
		t.Fatalf("askViaDaemonIO returned error: %v", err)
	}

	var cmds []daemon.Command
	for c := range serverCmds {
		cmds = append(cmds, c)
	}
	if len(cmds) != 1 || cmds[0].Type != "prompt" {
		t.Fatalf("expected only initial prompt command, got %+v", cmds)
	}
}

func TestAskViaDaemonCancelDoesNotWritePermission(t *testing.T) {
	t.Parallel()

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	stdinR, stdinW := io.Pipe()
	defer stdinR.Close()
	defer stdinW.Close()

	var stdout, stderr bytes.Buffer
	permSent := make(chan struct{})
	serverCmds := make(chan daemon.Command, 4)

	go func() {
		defer close(serverCmds)
		r := bufio.NewReader(serverConn)
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var cmd daemon.Command
		if json.Unmarshal(line, &cmd) == nil {
			serverCmds <- cmd
		}

		evBytes, _ := json.Marshal(daemon.Event{
			Type:      "permission_request",
			RequestID: "perm-cancel",
			ToolCall:  &acp.PermissionToolCall{Title: "run command"},
			Options:   []acp.PermissionOption{{OptionID: "allow", Name: "Allow"}},
		})
		_, _ = serverConn.Write(append(evBytes, '\n'))
		close(permSent)

		for {
			extra, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var c daemon.Command
			if json.Unmarshal(extra, &c) == nil {
				serverCmds <- c
			}
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-permSent
		time.Sleep(25 * time.Millisecond)
		cancel()
	}()

	err := askViaDaemonIO(ctx, clientConn, stdinR, &stdout, &stderr, "do work", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	var sawCancel, sawPerm bool
	for c := range serverCmds {
		switch c.Type {
		case "cancel":
			sawCancel = true
		case "permission":
			sawPerm = true
		}
	}
	if !sawCancel {
		t.Fatalf("expected cancel command to be sent to daemon")
	}
	if sawPerm {
		t.Fatalf("expected no permission command after context cancellation")
	}
}

func TestAskViaDaemonConcurrentToolUpdateAndPermissionNoRace(t *testing.T) {
	t.Parallel()

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	stdinR, stdinW := io.Pipe()
	defer stdinR.Close()
	defer stdinW.Close()

	var stdout, stderr bytes.Buffer

	go func() {
		r := bufio.NewReader(serverConn)
		_, _ = r.ReadBytes('\n') // initial prompt

		writeEv := func(ev daemon.Event) {
			b, _ := json.Marshal(ev)
			_, _ = serverConn.Write(append(b, '\n'))
		}

		// Trigger permission prompt (writes to stderr on permission goroutine)
		// concurrently with tool_call updates (writes to stderr on main loop).
		writeEv(daemon.Event{
			Type:      "permission_request",
			RequestID: "perm-race",
			ToolCall:  &acp.PermissionToolCall{Title: "edit file"},
			Options:   []acp.PermissionOption{{OptionID: "allow", Name: "Allow"}},
		})
		for range 5 {
			writeEv(daemon.Event{
				Type: "update",
				Update: &acp.SessionUpdate{
					Kind:  "tool_call",
					Title: "reading theme.qml",
				},
			})
		}
		writeEv(daemon.Event{Type: "state", Busy: true})
		writeEv(daemon.Event{Type: "prompt_done"})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := askViaDaemonIO(ctx, clientConn, stdinR, &stdout, &stderr, "check theme", nil); err != nil {
		t.Fatalf("askViaDaemonIO returned error: %v", err)
	}
	if !strings.Contains(stderr.String(), "[tool] reading theme.qml") {
		t.Fatalf("expected tool_call output in stderr, got %q", stderr.String())
	}
}

func TestRunSupervisorWithShellNoneRunsDaemonOnly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	layout := paths.Layout{
		ConfigDir:  filepath.Join(root, "config", "knit"),
		DataDir:    filepath.Join(root, "data", "knit"),
		StateDir:   filepath.Join(root, "state", "knit"),
		RuntimeDir: filepath.Join(root, "run", "knit"),
	}
	cfg := config.Default()
	cfg.Shell = config.ShellNone
	cfg.Compositor = config.CompositorNone

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runSupervisorWith(ctx, layout, execx.OSRunner{}, cfg, "")
	}()

	// Wait for daemon socket to come up without spawning Quickshell.
	deadline := time.Now().Add(3 * time.Second)
	var conn net.Conn
	var err error
	for time.Now().Before(deadline) {
		conn, err = net.Dial("unix", layout.SocketFile())
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		cancel()
		<-done
		t.Fatalf("daemon socket did not start in shell=none mode: %v", err)
	}
	_ = conn.Close()

	// Core-managed AGENTS.md should exist in draft/ without Hyprland or Quickshell sections.
	agentsBytes, err := os.ReadFile(filepath.Join(layout.DraftDir(), "AGENTS.md"))
	if err != nil {
		cancel()
		<-done
		t.Fatalf("expected draft/AGENTS.md: %v", err)
	}
	if strings.Contains(string(agentsBytes), "Quickshell QML Surface") || strings.Contains(string(agentsBytes), "Hyprland Lua Overrides") {
		cancel()
		<-done
		t.Fatalf("expected shell=none & compositor=none AGENTS.md to omit both sections:\n%s", agentsBytes)
	}

	cancel()
	select {
	case runErr := <-done:
		if runErr != nil {
			t.Fatalf("runSupervisorWith returned error on clean cancel: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for daemon-only supervisor shutdown")
	}
}

func TestBuildContextSpecAndDirectACPEvaluatorGuard(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	quickshellDir := filepath.Join(root, "config", "quickshell")
	if err := os.MkdirAll(quickshellDir, 0o755); err != nil {
		t.Fatal(err)
	}
	layout := paths.Layout{
		ConfigDir: filepath.Join(root, "config", "knit"),
		DataDir:   filepath.Join(root, "data", "knit"),
	}

	cfgNone := config.Default()
	cfgNone.Shell = config.ShellNone
	specNone := buildContextSpec(layout, cfgNone, "")
	if specNone.ShellDir != "" {
		t.Fatalf("expected empty ShellDir when shell=none, got %q", specNone.ShellDir)
	}

	// When askDirectACP runs outside draftDir, evaluator must force ask mode.
	cfgDraft := config.Default()
	evalOutside := newDirectACPEvaluator(cfgDraft, layout, specNone, false)
	dec := evalOutside.Evaluate(acp.PermissionRequest{
		ToolCall: acp.PermissionToolCall{
			Kind:      "edit",
			Locations: []acp.ToolCallLocation{{Path: filepath.Join(layout.DraftDir(), "prefs.json")}},
		},
		Options: []acp.PermissionOption{{OptionID: "once", Name: "Allow once", Kind: "allow_once"}},
	})
	if dec.Allow {
		t.Fatalf("expected direct ACP outside draftDir to force ask mode, got %+v", dec)
	}
}

func TestRunInspectShotRejectsUnknownFlagsAndExtraPositionals(t *testing.T) {
	t.Parallel()

	layout := paths.Layout{ConfigDir: t.TempDir(), DataDir: t.TempDir(), RuntimeDir: t.TempDir()}
	if err := runInspect(context.Background(), layout, execx.OSRunner{}, []string{"shot", "--bogus"}); err == nil {
		t.Fatal("expected error for unknown --bogus flag")
	}
	if err := runInspect(context.Background(), layout, execx.OSRunner{}, []string{"shot", "/tmp/a.png", "/tmp/b.png"}); err == nil {
		t.Fatal("expected error for extra positional shot argument")
	}
}

type recordedExecRunner struct {
	calls []string
	fail  map[string]error
}

func (r *recordedExecRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, line)
	if err, ok := r.fail[name]; ok {
		return nil, err
	}
	return []byte(`{"colorScheme":"light"}`), nil
}

func (r *recordedExecRunner) LookPath(name string) (string, error) {
	return "/usr/bin/" + name, nil
}

func TestApplyThemeRoutesThroughShellIPCAndHonorsOSOnly(t *testing.T) {
	t.Parallel()

	layout := paths.Layout{ConfigDir: t.TempDir(), DataDir: t.TempDir(), RuntimeDir: t.TempDir()}
	cfg := config.Default()

	t.Run("default routes through qs ipc setTheme", func(t *testing.T) {
		r := &recordedExecRunner{}
		if err := applyTheme(context.Background(), layout, r, cfg, theme.Light, "", false); err != nil {
			t.Fatalf("applyTheme failed: %v", err)
		}
		joined := strings.Join(r.calls, "\n")
		if !strings.Contains(joined, "qs ipc call agent setTheme light") {
			t.Fatalf("expected qs ipc setTheme light, got:\n%s", joined)
		}
		if strings.Contains(joined, "dconf") {
			t.Fatalf("expected no direct dconf call when IPC succeeded, got:\n%s", joined)
		}
	})

	t.Run("with wallpaper sets wallpaper then theme via IPC", func(t *testing.T) {
		r := &recordedExecRunner{}
		if err := applyTheme(context.Background(), layout, r, cfg, theme.Light, "/w/day.jpg", false); err != nil {
			t.Fatalf("applyTheme failed: %v", err)
		}
		joined := strings.Join(r.calls, "\n")
		if !strings.Contains(joined, "qs ipc call agent setWallpaper light /w/day.jpg") ||
			!strings.Contains(joined, "qs ipc call agent setTheme light") {
			t.Fatalf("expected setWallpaper + setTheme via IPC, got:\n%s", joined)
		}
	})

	t.Run("osOnly bypasses qs ipc and updates dconf directly", func(t *testing.T) {
		r := &recordedExecRunner{}
		if err := applyTheme(context.Background(), layout, r, cfg, theme.Dark, "", true); err != nil {
			t.Fatalf("applyTheme --os-only failed: %v", err)
		}
		joined := strings.Join(r.calls, "\n")
		if strings.Contains(joined, "qs ipc") {
			t.Fatalf("expected --os-only not to call qs ipc, got:\n%s", joined)
		}
		if !strings.Contains(joined, "dconf write /org/gnome/desktop/interface/color-scheme 'prefer-dark'") {
			t.Fatalf("expected direct dconf call, got:\n%s", joined)
		}
	})

	t.Run("ipc failure falls back to OS applier", func(t *testing.T) {
		r := &recordedExecRunner{fail: map[string]error{"qs": errors.New("not running")}}
		if err := applyTheme(context.Background(), layout, r, cfg, theme.Light, "", false); err != nil {
			t.Fatalf("applyTheme fallback failed: %v", err)
		}
		joined := strings.Join(r.calls, "\n")
		if !strings.Contains(joined, "dconf write /org/gnome/desktop/interface/color-scheme 'prefer-light'") {
			t.Fatalf("expected dconf fallback when qs fails, got:\n%s", joined)
		}
	})
}

func TestRunLogsIO(t *testing.T) {
	t.Parallel()

	store := transcript.NewStore(transcript.Config{Dir: filepath.Join(t.TempDir(), "transcripts")})

	t.Run("empty store prints friendly message", func(t *testing.T) {
		var buf bytes.Buffer
		if err := runLogsIO(store, nil, &buf); err != nil {
			t.Fatalf("runLogsIO empty: %v", err)
		}
		if !strings.Contains(buf.String(), "No transcripts found.") {
			t.Fatalf("unexpected empty output: %q", buf.String())
		}
	})

	allow := true
	for _, e := range []transcript.Entry{
		{Type: "prompt_started", SessionID: "sess-a", PromptText: "check theme"},
		{Type: "update", SessionID: "sess-a", Update: &transcript.UpdateRecord{Kind: "agent_thought_chunk", Text: "thinking"}},
		{Type: "policy_decision", SessionID: "sess-a", ToolKind: "read", ToolTitle: "Read prefs", Allowed: &allow, Reason: "within draft"},
		{Type: "update", SessionID: "sess-a", Update: &transcript.UpdateRecord{Kind: "agent_message_chunk", Text: "Done."}},
		{Type: "prompt_done", SessionID: "sess-a", StopReason: "end_turn"},
	} {
		if err := store.Append(e); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("list shows session summary", func(t *testing.T) {
		var buf bytes.Buffer
		if err := runLogsIO(store, []string{"--list"}, &buf); err != nil {
			t.Fatalf("--list failed: %v", err)
		}
		if !strings.Contains(buf.String(), "sess-a") || !strings.Contains(buf.String(), "1 prompts") {
			t.Fatalf("unexpected --list output:\n%s", buf.String())
		}
	})

	t.Run("human timeline omits thoughts by default and includes with flag", func(t *testing.T) {
		var buf bytes.Buffer
		if err := runLogsIO(store, nil, &buf); err != nil {
			t.Fatalf("default logs failed: %v", err)
		}
		if strings.Contains(buf.String(), "THOUGHT:") || !strings.Contains(buf.String(), "Done.") || !strings.Contains(buf.String(), "POLICY allow") {
			t.Fatalf("unexpected default output:\n%s", buf.String())
		}

		buf.Reset()
		if err := runLogsIO(store, []string{"--thoughts", "sess-a"}, &buf); err != nil {
			t.Fatalf("--thoughts failed: %v", err)
		}
		if !strings.Contains(buf.String(), "THOUGHT:") || !strings.Contains(buf.String(), "thinking") {
			t.Fatalf("expected THOUGHT output, got:\n%s", buf.String())
		}
	})

	t.Run("json and tail emit bounded NDJSON", func(t *testing.T) {
		var buf bytes.Buffer
		if err := runLogsIO(store, []string{"--json", "--tail", "2"}, &buf); err != nil {
			t.Fatalf("--json --tail failed: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %d NDJSON lines, want 2:\n%s", len(lines), buf.String())
		}
		var last transcript.Entry
		if err := json.Unmarshal([]byte(lines[1]), &last); err != nil || last.Type != "prompt_done" {
			t.Fatalf("unexpected last NDJSON line: %q (err=%v)", lines[1], err)
		}
	})

	t.Run("missing named session and bad flags return errors", func(t *testing.T) {
		var buf bytes.Buffer
		if err := runLogsIO(store, []string{"nonexistent"}, &buf); err == nil {
			t.Fatal("expected error for missing named session")
		}
		if err := runLogsIO(store, []string{"--tail", "0"}, &buf); err == nil {
			t.Fatal("expected error for --tail 0")
		}
		if err := runLogsIO(store, []string{"--bogus"}, &buf); err == nil {
			t.Fatal("expected error for unknown flag")
		}
	})
}
