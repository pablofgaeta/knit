package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
	"github.com/pablofgaeta/knit/runtime/internal/config"
	"github.com/pablofgaeta/knit/runtime/internal/paths"
	"github.com/pablofgaeta/knit/runtime/internal/policy"
	"github.com/pablofgaeta/knit/runtime/internal/transcript"
	"github.com/pablofgaeta/knit/runtime/internal/userstore"
)

type pipeTransport struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p *pipeTransport) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeTransport) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeTransport) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

type fakeACPServer struct {
	r *bufio.Reader
	w io.WriteCloser
}

func newFakeACPFactory(handler func(srv *fakeACPServer)) AgentFactory {
	return func(_ context.Context, onUpdate acp.UpdateHandler, onPerm acp.PermissionHandler) (*acp.Client, error) {
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		srv := &fakeACPServer{r: bufio.NewReader(c2sR), w: s2cW}
		go func() {
			defer srv.w.Close()
			handler(srv)
		}()
		return acp.NewClient(acp.ClientOptions{
			Transport:    &pipeTransport{r: s2cR, w: c2sW},
			OnUpdate:     onUpdate,
			OnPermission: onPerm,
		})
	}
}

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
}

func (s *fakeACPServer) read() (rpcMsg, bool) {
	line, err := s.r.ReadBytes('\n')
	if err != nil {
		return rpcMsg{}, false
	}
	var m rpcMsg
	if err := json.Unmarshal(line, &m); err != nil {
		return rpcMsg{}, false
	}
	return m, true
}

func (s *fakeACPServer) write(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = s.w.Write(append(data, '\n'))
}

func startTestServer(t *testing.T, cfg Config) string {
	t.Helper()
	if cfg.SocketPath == "" {
		cfg.SocketPath = filepath.Join(t.TempDir(), "knit.sock")
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = t.TempDir()
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := NewServer(cfg)
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cfg.SocketPath
}

func dialUnix(t *testing.T, sock string) (net.Conn, *bufio.Reader) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		conn, err := net.Dial("unix", sock)
		if err == nil {
			return conn, bufio.NewReader(conn)
		}
		if time.Now().After(deadline) {
			t.Fatalf("failed to dial %s: %v", sock, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readEvent(t *testing.T, r *bufio.Reader) Event {
	t.Helper()
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read daemon event: %v", err)
	}
	var ev Event
	if err := json.Unmarshal(line, &ev); err != nil {
		t.Fatalf("unmarshal daemon event %q: %v", string(line), err)
	}
	return ev
}

func sendCmd(t *testing.T, conn net.Conn, cmd Command) {
	t.Helper()
	data, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		t.Fatalf("write daemon cmd: %v", err)
	}
}

func TestServePromptStreamsUpdatesAndSurvivesClientReconnect(t *testing.T) {
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, ok := srv.read()
		if !ok {
			return
		}
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(initReq.ID),
			"result": map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "TestAgent", "version": "1.0"},
			},
		})
		newReq, ok := srv.read()
		if !ok {
			return
		}
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(newReq.ID),
			"result":  map[string]any{"sessionId": "sess_persistent"},
		})
		for {
			promptReq, ok := srv.read()
			if !ok {
				return
			}
			srv.write(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "sess_persistent",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Done!"},
					},
				},
			})
			srv.write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(promptReq.ID),
				"result":  map[string]any{"stopReason": "end_turn"},
			})
		}
	})

	sock := startTestServer(t, Config{AgentFactory: factory})

	c1, r1 := dialUnix(t, sock)
	initEv := readEvent(t, r1)
	if initEv.Type != "state" || initEv.SessionID != "" {
		t.Fatalf("unexpected initial state: %+v", initEv)
	}

	// Send two back-to-back prompts immediately on prompt_done to verify no busy race.
	for i := 0; i < 2; i++ {
		sendCmd(t, c1, Command{Type: "prompt", Text: fmt.Sprintf("Turn %d", i+1)})
		gotUpdate := false
		for {
			ev := readEvent(t, r1)
			if ev.Type == "error" {
				t.Fatalf("unexpected error on turn %d: %s", i+1, ev.Error)
			}
			if ev.Type == "update" && ev.Update != nil && ev.Update.Content != nil && ev.Update.Content.Text == "Done!" {
				gotUpdate = true
			}
			if ev.Type == "prompt_done" {
				if ev.Error != "" || ev.StopReason != "end_turn" {
					t.Fatalf("unexpected prompt_done: %+v", ev)
				}
				break
			}
		}
		if !gotUpdate {
			t.Fatalf("expected streamed update on turn %d", i+1)
		}
	}
	_ = c1.Close()

	// Client 2 reconnects (simulating a Quickshell reload) and sees the persistent sessionId.
	c2, r2 := dialUnix(t, sock)
	defer c2.Close()

	reconnected := readEvent(t, r2)
	if reconnected.Type != "state" || reconnected.SessionID != "sess_persistent" || reconnected.AgentName != "TestAgent" {
		t.Fatalf("expected persistent session on reconnect, got %+v", reconnected)
	}
}

func TestServeConcurrentPermissionsRoundTrip(t *testing.T) {
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": "sess_perm"}})

		promptReq, _ := srv.read()
		// Emit two concurrent permission requests before awaiting either reply.
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      42,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess_perm",
				"toolCall":  map[string]any{"toolCallId": "tc_1", "title": "Write widget 1"},
				"options":   []map[string]any{{"optionId": "allow_once", "name": "Allow once"}},
			},
		})
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      43,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess_perm",
				"toolCall":  map[string]any{"toolCallId": "tc_2", "title": "Write widget 2"},
				"options":   []map[string]any{{"optionId": "allow_once", "name": "Allow once"}},
			},
		})

		_, _ = srv.read()
		_, _ = srv.read()

		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		_, _ = srv.read()
	})

	sock := startTestServer(t, Config{AgentFactory: factory})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	sendCmd(t, conn, Command{Type: "prompt", Text: "Write two widgets"})

	resolved := 0
	for {
		ev := readEvent(t, r)
		if ev.Type == "permission_request" {
			sendCmd(t, conn, Command{
				Type:      "permission",
				RequestID: ev.RequestID,
				OptionID:  "allow_once",
			})
			resolved++
		}
		if ev.Type == "prompt_done" {
			if ev.Error != "" || ev.StopReason != "end_turn" {
				t.Fatalf("unexpected prompt_done: %+v", ev)
			}
			if resolved != 2 {
				t.Fatalf("resolved %d permissions, want 2", resolved)
			}
			return
		}
	}
}

func TestServeRecoversAfterDeadACPSubprocess(t *testing.T) {
	var launches atomic.Int32
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		n := launches.Add(1)
		initReq, ok := srv.read()
		if !ok {
			return
		}
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq, ok := srv.read()
		if !ok {
			return
		}
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": fmt.Sprintf("sess_%d", n)}})
		promptReq, ok := srv.read()
		if !ok {
			return
		}
		if n == 1 {
			// Crash immediately mid-turn by closing pipe.
			return
		}
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		_, _ = srv.read()
	})

	sock := startTestServer(t, Config{AgentFactory: factory})
	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r)

	// First prompt fails when agent crashes.
	sendCmd(t, conn, Command{Type: "prompt", Text: "Crash once"})
	for {
		ev := readEvent(t, r)
		if ev.Type == "prompt_done" {
			if ev.Error == "" {
				t.Fatal("expected error from crashed agent")
			}
			break
		}
	}

	// Second prompt transparently spawns a fresh agent and succeeds.
	sendCmd(t, conn, Command{Type: "prompt", Text: "Try again"})
	for {
		ev := readEvent(t, r)
		if ev.Type == "prompt_done" {
			if ev.Error != "" || ev.SessionID != "sess_2" {
				t.Fatalf("expected recovery on sess_2, got %+v", ev)
			}
			return
		}
	}
}

func TestServeAutoAuthenticatesOnAuthRequired(t *testing.T) {
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, _ := srv.read()
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(initReq.ID),
			"result": map[string]any{
				"protocolVersion": 1,
				"authMethods":     []map[string]any{{"id": "oauth-personal", "name": "Google"}},
			},
		})
		firstNew, _ := srv.read()
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(firstNew.ID),
			"error":   map[string]any{"code": acp.ErrAuthRequiredCode, "message": "Authentication required"},
		})
		authReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(authReq.ID), "result": map[string]any{}})
		secondNew, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(secondNew.ID), "result": map[string]any{"sessionId": "sess_authed"}})
		promptReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(promptReq.ID), "result": map[string]any{"stopReason": "end_turn"}})
		_, _ = srv.read()
	})

	sock := startTestServer(t, Config{AuthMethod: "oauth-personal", AgentFactory: factory})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r)

	sendCmd(t, conn, Command{Type: "prompt", Text: "Hello"})
	for {
		ev := readEvent(t, r)
		if ev.Type == "prompt_done" {
			if ev.Error != "" || ev.SessionID != "sess_authed" {
				t.Fatalf("unexpected prompt_done: %+v", ev)
			}
			return
		}
	}
}

func TestServeWatchdogEventBroadcastAndSlowClientDoesNotBlock(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "knit.sock")
	ctx, cancel := context.WithCancel(context.Background())
	srv := NewServer(Config{SocketPath: sock, WorkDir: t.TempDir()})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// Slow client connects and never reads.
	slow, _ := dialUnix(t, sock)
	defer slow.Close()

	// Healthy client reads every broadcast in lockstep while slow never reads,
	// proving slow is dropped on queue overflow without blocking healthy.
	healthy, r := dialUnix(t, sock)
	defer healthy.Close()
	_ = readEvent(t, r) // initial state

	const totalFlood = clientOutQueueSize + 20
	var lastWatchdog Event
	for i := 0; i < totalFlood; i++ {
		srv.NotifyWatchdog("recovered", "reverted-preview -> snap-1", "SyntaxError in widget.qml")
		// NotifyWatchdog emits 1 watchdog event + 1 state event.
		for seen := 0; seen < 2; seen++ {
			ev := readEvent(t, r)
			if ev.Type == "watchdog" {
				lastWatchdog = ev
			}
		}
	}

	if lastWatchdog.Type != "watchdog" || lastWatchdog.Kind != "recovered" || lastWatchdog.Recovery != "reverted-preview -> snap-1" {
		t.Fatalf("unexpected watchdog event: %+v", lastWatchdog)
	}
}

func TestServePolicyAutoApprovesDraftAndPromptsExternal(t *testing.T) {
	root := t.TempDir()
	draftDir := filepath.Join(root, "draft")
	flakeDir := filepath.Join(root, "nixfiles")
	if err := os.MkdirAll(draftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(flakeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": "sess_pol"}})

		promptReq, _ := srv.read()

		// 1. In-draft edit should be auto-approved without broadcasting permission_request.
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      101,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess_pol",
				"toolCall": map[string]any{
					"toolCallId": "tc_draft",
					"title":      "Edit prefs",
					"kind":       "edit",
					"locations":  []map[string]any{{"path": filepath.Join(draftDir, "prefs.json")}},
				},
				"options": []map[string]any{
					{"optionId": "once", "name": "Allow once", "kind": "allow_once"},
					{"optionId": "always", "name": "Allow always", "kind": "allow_always"},
				},
			},
		})
		resp1, ok := srv.read()
		if !ok {
			return
		}
		var permResp1 acp.PermissionResponse
		_ = json.Unmarshal(resp1.Result, &permResp1)
		if permResp1.Outcome.Outcome != "selected" || permResp1.Outcome.OptionID != "once" {
			t.Errorf("expected auto-approved allow_once, got %+v", permResp1)
		}

		// 2. flakePath edit must still prompt the user interactively.
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      102,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess_pol",
				"toolCall": map[string]any{
					"toolCallId": "tc_flake",
					"title":      "Edit flake.nix",
					"kind":       "edit",
					"locations":  []map[string]any{{"path": filepath.Join(flakeDir, "flake.nix")}},
				},
				"options": []map[string]any{
					{"optionId": "once", "name": "Allow once", "kind": "allow_once"},
				},
			},
		})
		_, _ = srv.read()

		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		_, _ = srv.read()
	})

	eval := policy.NewEvaluator(policy.Config{
		Mode:      "draft",
		DraftDir:  draftDir,
		FlakePath: flakeDir,
	})
	sock := startTestServer(t, Config{
		WorkDir:      draftDir,
		AgentFactory: factory,
		Policy:       eval,
	})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	sendCmd(t, conn, Command{Type: "prompt", Text: "Edit both"})

	var prompted []string
	for {
		ev := readEvent(t, r)
		if ev.Type == "permission_request" {
			prompted = append(prompted, ev.ToolCall.ToolCallID)
			sendCmd(t, conn, Command{Type: "permission", RequestID: ev.RequestID, OptionID: "once"})
		}
		if ev.Type == "prompt_done" {
			break
		}
	}
	if len(prompted) != 1 || prompted[0] != "tc_flake" {
		t.Fatalf("expected only tc_flake to prompt user, got %v", prompted)
	}
}

func TestServeAutoPreviewTriggersBeforePromptDoneWithSelectiveChanges(t *testing.T) {
	root := t.TempDir()
	layout := paths.Layout{
		DataDir:    filepath.Join(root, "data"),
		StateDir:   filepath.Join(root, "state"),
		RuntimeDir: filepath.Join(root, "run"),
	}
	store := userstore.Store{Layout: layout}
	if _, err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	var (
		mu            sync.Mutex
		reloadHistory []userstore.OverlayChanges
		turnNumber    int
	)

	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": "sess_prev"}})

		for {
			promptReq, ok := srv.read()
			if !ok {
				return
			}
			turnNumber++
			switch turnNumber {
			case 1:
				// Read-only turn: no draft edits -> no preview or reload.
			case 2:
				// Widget edit turn: should auto-preview and emit Widgets-only change.
				_ = os.WriteFile(filepath.Join(layout.DraftDir(), "widgets", "Badge.qml"), []byte("import QtQuick\nText { text: \"hi\" }\n"), 0o644)
			case 3:
				// Already previewing; compositor edit should still trigger Compositor reload.
				_ = os.WriteFile(filepath.Join(layout.DraftDir(), "compositor", "hypr.lua"), []byte("-- override\n"), 0o644)
			}
			srv.write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(promptReq.ID),
				"result":  map[string]any{"stopReason": "end_turn"},
			})
		}
	})

	sock := startTestServer(t, Config{
		WorkDir:      layout.DraftDir(),
		AgentFactory: factory,
		AutoPreview:  true,
		DigestFn:     store.Digest,
		Overlay:      store,
		OnOverlayChanged: func(_ context.Context, ch userstore.OverlayChanges) {
			mu.Lock()
			reloadHistory = append(reloadHistory, ch)
			mu.Unlock()
		},
	})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	runTurn := func(text string) Event {
		sendCmd(t, conn, Command{Type: "prompt", Text: text})
		sawDone := false
		for {
			ev := readEvent(t, r)
			if ev.Type == "prompt_done" {
				sawDone = true
				continue
			}
			if sawDone && ev.Type == "state" {
				return ev
			}
		}
	}

	// Turn 1: read-only -> not previewing, no reload.
	st1 := runTurn("Just checking")
	if st1.Previewing {
		t.Fatal("expected read-only turn not to trigger preview")
	}

	// Turn 2: widget edit -> previewing=true already on state after prompt_done, Widgets reload only.
	st2 := runTurn("Add badge widget")
	if !st2.Previewing {
		t.Fatal("expected widget edit turn to auto-preview before prompt_done")
	}

	// Turn 3: compositor edit while already previewing -> Compositor reload.
	st3 := runTurn("Tweak hypr")
	if !st3.Previewing {
		t.Fatal("expected previewing to remain true")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reloadHistory) != 2 {
		t.Fatalf("expected 2 reloads, got %d: %+v", len(reloadHistory), reloadHistory)
	}
	if reloadHistory[0] != (userstore.OverlayChanges{Widgets: true}) {
		t.Fatalf("turn 2 reload = %+v, want Widgets only", reloadHistory[0])
	}
	if reloadHistory[1] != (userstore.OverlayChanges{Compositor: true}) {
		t.Fatalf("turn 3 reload = %+v, want Compositor only", reloadHistory[1])
	}
}

func TestServeCancelledTurnAndDisabledAutoPreviewSkipReload(t *testing.T) {
	root := t.TempDir()
	layout := paths.Layout{
		DataDir:    filepath.Join(root, "data"),
		StateDir:   filepath.Join(root, "state"),
		RuntimeDir: filepath.Join(root, "run"),
	}
	store := userstore.Store{Layout: layout}
	if _, err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	var reloads atomic.Int32
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": "sess_cancel"}})
		promptReq, _ := srv.read()
		_ = os.WriteFile(filepath.Join(layout.DraftDir(), "widgets", "Half.qml"), []byte("bad"), 0o644)
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "cancelled"},
		})
		_, _ = srv.read()
	})

	sock := startTestServer(t, Config{
		WorkDir:      layout.DraftDir(),
		AgentFactory: factory,
		AutoPreview:  true,
		DigestFn:     store.Digest,
		Overlay:      store,
		OnOverlayChanged: func(_ context.Context, _ userstore.OverlayChanges) {
			reloads.Add(1)
		},
	})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r)

	sendCmd(t, conn, Command{Type: "prompt", Text: "Cancel me"})
	for {
		ev := readEvent(t, r)
		if ev.Type == "prompt_done" {
			break
		}
	}
	if reloads.Load() != 0 {
		t.Fatalf("expected 0 reloads on cancelled turn, got %d", reloads.Load())
	}
	if st, _ := store.Status(); st.Previewing {
		t.Fatal("expected cancelled turn not to enter preview mode")
	}
}

func TestServeResetMidTurnSuppressesStalePromptDone(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": "sess_old"}})
		promptReq, _ := srv.read()
		close(started)
		<-release
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
	})

	sock := startTestServer(t, Config{AgentFactory: factory})
	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r)

	sendCmd(t, conn, Command{Type: "prompt", Text: "Long turn"})
	<-started
	sendCmd(t, conn, Command{Type: "reset"})

	// Wait for state event showing cleared session after reset.
	for {
		ev := readEvent(t, r)
		if ev.Type == "state" && ev.SessionID == "" && !ev.Busy {
			break
		}
	}
	close(release)

	_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	line, err := r.ReadBytes('\n')
	if err == nil {
		var ev Event
		if json.Unmarshal(line, &ev) == nil && ev.Type == "prompt_done" {
			t.Fatalf("unexpected stale prompt_done after reset: %+v", ev)
		}
	}
}

func TestServeCancelCommandSuppressesAutoPreviewEvenOnEndTurn(t *testing.T) {
	root := t.TempDir()
	layout := paths.Layout{
		DataDir:    filepath.Join(root, "data"),
		StateDir:   filepath.Join(root, "state"),
		RuntimeDir: filepath.Join(root, "run"),
	}
	store := userstore.Store{Layout: layout}
	if _, err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	var reloads atomic.Int32
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		initReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq, _ := srv.read()
		srv.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": "sess_c2"}})
		promptReq, _ := srv.read()
		close(started)
		// Wait for session/cancel notification, then return stopReason: "end_turn" anyway.
		_, _ = srv.read()
		_ = os.WriteFile(filepath.Join(layout.DraftDir(), "widgets", "Race.qml"), []byte("bad"), 0o644)
		srv.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		_, _ = srv.read()
	})

	sock := startTestServer(t, Config{
		WorkDir:      layout.DraftDir(),
		AgentFactory: factory,
		AutoPreview:  true,
		DigestFn:     store.Digest,
		Overlay:      store,
		OnOverlayChanged: func(_ context.Context, _ userstore.OverlayChanges) {
			reloads.Add(1)
		},
	})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r)

	sendCmd(t, conn, Command{Type: "prompt", Text: "Cancel race"})
	<-started
	sendCmd(t, conn, Command{Type: "cancel"})
	for {
		ev := readEvent(t, r)
		if ev.Type == "prompt_done" {
			break
		}
	}
	if reloads.Load() != 0 {
		t.Fatalf("expected 0 reloads when cancel raced with end_turn, got %d", reloads.Load())
	}
	if st, _ := store.Status(); st.Previewing {
		t.Fatal("expected cancelled prompt not to preview even on end_turn")
	}
}

func TestServeOverlayCommandUsesTargetedDiffAndSkipsNoOpKeepReload(t *testing.T) {
	root := t.TempDir()
	layout := paths.Layout{
		DataDir:    filepath.Join(root, "data"),
		StateDir:   filepath.Join(root, "state"),
		RuntimeDir: filepath.Join(root, "run"),
	}
	store := userstore.Store{Layout: layout}
	if _, err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout.DraftDir(), "compositor", "hypr.lua"), []byte("-- keybind\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		mu      sync.Mutex
		reloads []userstore.OverlayChanges
	)
	sock := startTestServer(t, Config{
		WorkDir:                layout.DraftDir(),
		Overlay:                store,
		ActiveDigestFn:         store.ActiveDigest,
		LatestSnapshotDigestFn: store.LatestSnapshotDigest,
		OnOverlayChanged: func(_ context.Context, ch userstore.OverlayChanges) {
			mu.Lock()
			reloads = append(reloads, ch)
			mu.Unlock()
		},
	})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	// Previewing compositor/hypr.lua should only request Compositor reload (no QML restart).
	sendCmd(t, conn, Command{Type: "overlay", Action: "preview"})
	st1 := readEvent(t, r)
	if !st1.Previewing {
		t.Fatalf("expected previewing=true, got %+v", st1)
	}

	// Keeping an already-previewing overlay has identical active contents -> 0 reloads.
	sendCmd(t, conn, Command{Type: "overlay", Action: "keep", Message: "keep hypr bind"})
	st2 := readEvent(t, r)
	if st2.Previewing {
		t.Fatalf("expected previewing=false after keep, got %+v", st2)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reloads) != 1 || reloads[0] != (userstore.OverlayChanges{Compositor: true}) {
		t.Fatalf("expected single Compositor-only reload, got %+v", reloads)
	}
}

func TestDaemonAppliesConfiguredSessionModeAndModel(t *testing.T) {
	var (
		mu           sync.Mutex
		setModeID    string
		setModeSess  string
		setModelID   string
		setModelSess string
	)
	factory := func(_ context.Context, onUpdate acp.UpdateHandler, onPerm acp.PermissionHandler) (*acp.Client, error) {
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		tr := &pipeTransport{r: s2cR, w: c2sW}
		client, err := acp.NewClient(acp.ClientOptions{
			Transport:    tr,
			OnUpdate:     onUpdate,
			OnPermission: onPerm,
		})
		if err != nil {
			_ = tr.Close()
			return nil, err
		}

		go func() {
			defer s2cW.Close()
			br := bufio.NewReader(c2sR)
			for {
				line, err := br.ReadBytes('\n')
				if err != nil {
					return
				}
				var env struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
				}
				if err := json.Unmarshal(line, &env); err != nil {
					return
				}
				writeResp := func(result any) {
					raw, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"id":      env.ID,
						"result":  result,
					})
					_, _ = s2cW.Write(append(raw, '\n'))
				}
				switch env.Method {
				case "initialize":
					writeResp(map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "ModeFake", "version": "1"},
					})
				case "session/new":
					writeResp(map[string]any{
						"sessionId": "sess-auto",
						"modes": map[string]any{
							"currentModeId": "default",
							"availableModes": []map[string]any{
								{"id": "default", "name": "Default"},
								{"id": "auto", "name": "Auto"},
							},
						},
						"models": map[string]any{
							"currentModelId": "gemini-4-neon-high",
							"availableModels": []map[string]any{
								{"modelId": "gemini-4-neon-high", "name": "Gemini Neon (High)"},
								{"modelId": "gemini-helium-medium", "name": "Gemini Helium (Medium)"},
							},
						},
					})
				case "session/set_mode":
					var p acp.SetSessionModeParams
					_ = json.Unmarshal(env.Params, &p)
					mu.Lock()
					setModeSess = p.SessionID
					setModeID = p.ModeID
					mu.Unlock()
					writeResp(map[string]any{})
				case "session/set_model":
					var p acp.SetSessionModelParams
					_ = json.Unmarshal(env.Params, &p)
					mu.Lock()
					setModelSess = p.SessionID
					setModelID = p.ModelID
					mu.Unlock()
					writeResp(map[string]any{})
				case "session/prompt":
					writeResp(map[string]any{"stopReason": "end_turn"})
				}
			}
		}()
		return client, nil
	}

	sock := startTestServer(t, Config{
		SessionMode:  "auto",
		AgentModel:   "gemini-helium-medium",
		AgentFactory: factory,
	})
	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	sendCmd(t, conn, Command{Type: "prompt", Text: "hi"})
	for {
		ev := readEvent(t, r)
		if ev.Type == "prompt_done" {
			if ev.Error != "" {
				t.Fatalf("unexpected prompt error: %s", ev.Error)
			}
			break
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if setModeSess != "sess-auto" || setModeID != "auto" {
		t.Fatalf("session/set_mode = (%q, %q), want (sess-auto, auto)", setModeSess, setModeID)
	}
	if setModelSess != "sess-auto" || setModelID != "gemini-helium-medium" {
		t.Fatalf("session/set_model = (%q, %q), want (sess-auto, gemini-helium-medium)", setModelSess, setModelID)
	}
}

func TestDaemonBroadcastsAuthStatusAndRecoversMidSessionAuthExpiry(t *testing.T) {
	var (
		authCalls    atomic.Int32
		sessionCount atomic.Int32
		promptCount  atomic.Int32
	)
	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		authed := false
		for {
			msg, ok := srv.read()
			if !ok {
				return
			}
			switch msg.Method {
			case "initialize":
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "AuthFake", "version": "1"},
						"authMethods": []map[string]any{
							{"id": "oauth-personal", "name": "Continue with Google", "description": "Log in with Google"},
						},
					},
				})
			case "session/new":
				if !authed {
					srv.write(map[string]any{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"error":   map[string]any{"code": acp.ErrAuthRequiredCode, "message": "Authentication required"},
					})
					continue
				}
				n := sessionCount.Add(1)
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{"sessionId": fmt.Sprintf("sess-%d", n)},
				})
			case "authenticate":
				authCalls.Add(1)
				authed = true
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{},
				})
			case "session/prompt":
				n := promptCount.Add(1)
				if n == 2 {
					// Simulate mid-session OAuth token expiry on the second turn.
					srv.write(map[string]any{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"error":   map[string]any{"code": acp.ErrAuthRequiredCode, "message": "Token expired"},
					})
					continue
				}
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}
		}
	})

	sock := startTestServer(t, Config{AgentFactory: factory})
	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	collectTurn := func(text string, cancelAuth bool) ([]Event, []Event, string) {
		sendCmd(t, conn, Command{Type: "prompt", Text: text})
		var authReqs []Event
		var authEvents []Event
		for {
			ev := readEvent(t, r)
			if ev.Type == "auth_request" {
				authReqs = append(authReqs, ev)
				if cancelAuth {
					sendCmd(t, conn, Command{Type: "auth", RequestID: ev.RequestID, Cancelled: true})
				} else {
					sendCmd(t, conn, Command{Type: "auth", RequestID: ev.RequestID, MethodID: "oauth-personal"})
				}
			}
			if ev.Type == "auth_status" {
				authEvents = append(authEvents, ev)
			}
			if ev.Type == "prompt_done" {
				return authReqs, authEvents, ev.Error
			}
		}
	}

	// Turn 0: cancelling auth_request aborts cleanly without invoking authenticate.
	reqs0, auth0, err0 := collectTurn("cancel-me", true)
	if len(reqs0) != 1 || len(reqs0[0].AuthMethods) != 1 || reqs0[0].AuthMethods[0].ID != "oauth-personal" {
		t.Fatalf("unexpected turn 0 auth_request: %+v", reqs0)
	}
	if len(auth0) != 0 || err0 != "sign-in cancelled" || authCalls.Load() != 0 {
		t.Fatalf("expected clean cancel with 0 auth calls, got auth=%+v err=%q calls=%d", auth0, err0, authCalls.Load())
	}

	// Turn 1: user confirms auth_request -> authenticate + auth_status events -> prompt succeeds.
	reqs1, auth1, err1 := collectTurn("hello", false)
	if err1 != "" {
		t.Fatalf("turn 1 failed: %s", err1)
	}
	if len(reqs1) != 1 || len(auth1) != 2 || auth1[0].Kind != "authenticating" || auth1[0].AuthName != "Continue with Google" || auth1[1].Kind != "done" {
		t.Fatalf("unexpected turn 1 auth flow: reqs=%+v events=%+v", reqs1, auth1)
	}

	// Turn 2: mid-session -32000 resets session, asks user via auth_request, re-authenticates, and retries cleanly.
	reqs2, auth2, err2 := collectTurn("second", false)
	if err2 != "" {
		t.Fatalf("turn 2 failed: %s", err2)
	}
	if len(reqs2) != 1 || len(auth2) != 2 || auth2[0].Kind != "authenticating" || auth2[1].Kind != "done" {
		t.Fatalf("unexpected turn 2 re-auth flow: reqs=%+v events=%+v", reqs2, auth2)
	}
	if authCalls.Load() != 2 || sessionCount.Load() != 2 {
		t.Fatalf("expected 2 auth calls and 2 sessions, got auth=%d sessions=%d", authCalls.Load(), sessionCount.Load())
	}
}

type stubOverlay struct {
	mu         sync.Mutex
	previewing bool
}

func (o *stubOverlay) Status() (userstore.Status, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return userstore.Status{Previewing: o.previewing}, nil
}

func (o *stubOverlay) Preview(context.Context) (userstore.Status, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.previewing = true
	return userstore.Status{Previewing: true}, nil
}

func (o *stubOverlay) Keep(context.Context, string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.previewing = false
	return "snap-kept", nil
}

func (o *stubOverlay) Undo(context.Context) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.previewing = false
	return "snap-base", nil
}

func TestTranscriptPersistenceSidecarAttachmentsAndReconnectReplay(t *testing.T) {
	draftDir := filepath.Join(t.TempDir(), "draft")
	if err := os.MkdirAll(draftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptDir := filepath.Join(t.TempDir(), "transcripts")
	tStore := transcript.NewStore(transcript.Config{Dir: transcriptDir})

	// Create a temporary image attachment to simulate a clipboard paste.
	srcImg := filepath.Join(t.TempDir(), "clip-test.png")
	imgPayload := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	if err := os.WriteFile(srcImg, imgPayload, 0o600); err != nil {
		t.Fatal(err)
	}

	eval := policy.NewEvaluator(policy.Config{
		Mode:     config.PolicyDraft,
		DraftDir: draftDir,
	})

	ov := &stubOverlay{}
	var digestCalls atomic.Int32
	var reloadCount atomic.Int32

	factory := newFakeACPFactory(func(srv *fakeACPServer) {
		for {
			msg, ok := srv.read()
			if !ok {
				return
			}
			switch msg.Method {
			case "initialize":
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "mock", "version": "1"}},
				})
			case "session/new":
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{"sessionId": "sess-replay-1"},
				})
			case "session/prompt":
				// 1. Auto-approved read inside draft.
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      "p-auto",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "sess-replay-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-1",
							"title":      "Read prefs",
							"kind":       "read",
							"locations":  []map[string]any{{"path": filepath.Join(draftDir, "prefs.json")}},
						},
						"options": []map[string]any{{"optionId": "allow-once", "name": "Allow", "kind": "allow_once"}},
					},
				})
				if _, ok := srv.read(); !ok {
					return
				}

				// 2. Escalated execute requiring interactive approval.
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      "p-ask",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "sess-replay-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-2",
							"title":      "Run shell command",
							"kind":       "execute",
						},
						"options": []map[string]any{{"optionId": "allow-exec", "name": "Allow", "kind": "allow_once"}},
					},
				})
				if _, ok := srv.read(); !ok {
					return
				}

				// 3. Stream tool updates + message chunks.
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-replay-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-2",
							"title":         "Run shell command",
							"status":        "in_progress",
						},
					},
				})
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-replay-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call_update",
							"toolCallId":    "tc-2",
							"status":        "completed",
						},
					},
				})
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-replay-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Updated "},
						},
					},
				})
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-replay-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "prefs."},
						},
					},
				})
				srv.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}
		}
	})

	sock := startTestServer(t, Config{
		AgentFactory: factory,
		Policy:       eval,
		AutoPreview:  true,
		DigestFn: func() (userstore.TreeDigest, error) {
			if digestCalls.Add(1) == 1 {
				return userstore.TreeDigest{Entries: map[string]string{"prefs.json": "v1"}}, nil
			}
			return userstore.TreeDigest{Entries: map[string]string{"prefs.json": "v2"}}, nil
		},
		Overlay: ov,
		OnOverlayChanged: func(context.Context, userstore.OverlayChanges) {
			reloadCount.Add(1)
		},
		Transcripts: tStore,
	})

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	sendCmd(t, conn, Command{Type: "prompt", Text: "update prefs", Images: []string{srcImg}})
	for {
		ev := readEvent(t, r)
		if ev.Type == "permission_request" {
			sendCmd(t, conn, Command{Type: "permission", RequestID: ev.RequestID, OptionID: "allow-exec"})
		}
		if ev.Type == "prompt_done" {
			if ev.Error != "" {
				t.Fatalf("prompt failed: %s", ev.Error)
			}
			break
		}
	}

	// Delete the original temporary image to verify the sidecar copy survives.
	if err := os.Remove(srcImg); err != nil {
		t.Fatal(err)
	}

	entries, err := tStore.ReadSession("latest")
	if err != nil {
		t.Fatalf("ReadSession(latest) failed: %v", err)
	}
	seenTypes := make(map[string]int)
	var persistedImg string
	var policyAllow, policyPrompt int
	for _, e := range entries {
		seenTypes[e.Type]++
		if e.Type == "prompt_started" && len(e.Images) == 1 {
			persistedImg = e.Images[0]
		}
		if e.Type == "policy_decision" && e.Allowed != nil {
			if *e.Allowed {
				policyAllow++
			} else {
				policyPrompt++
			}
		}
	}
	for _, wantType := range []string{"prompt_started", "policy_decision", "permission_resolved", "update", "auto_preview", "prompt_done"} {
		if seenTypes[wantType] == 0 {
			t.Errorf("missing expected transcript entry type %q (seen=%v)", wantType, seenTypes)
		}
	}
	if policyAllow != 1 || policyPrompt != 1 {
		t.Errorf("got policy allow=%d prompt=%d, want 1 and 1", policyAllow, policyPrompt)
	}
	if persistedImg == "" || persistedImg == srcImg {
		t.Fatalf("expected sidecar image path, got %q", persistedImg)
	}
	if gotBytes, err := os.ReadFile(persistedImg); err != nil || string(gotBytes) != string(imgPayload) {
		t.Fatalf("sidecar image missing or corrupted: err=%v", err)
	}
	if reloadCount.Load() != 1 {
		t.Fatalf("expected 1 auto-preview reload, got %d", reloadCount.Load())
	}

	// Second client connects: must receive state first, then history replay.
	conn2, r2 := dialUnix(t, sock)
	defer conn2.Close()
	evState := readEvent(t, r2)
	if evState.Type != "state" || evState.SessionID != "sess-replay-1" {
		t.Fatalf("expected initial state for sess-replay-1, got %+v", evState)
	}
	evHist := readEvent(t, r2)
	if evHist.Type != "history" || evHist.SessionID != "sess-replay-1" || len(evHist.Messages) != 2 {
		t.Fatalf("expected history with 2 messages, got %+v", evHist)
	}
	if evHist.Messages[0].Role != "user" || evHist.Messages[0].Text != "update prefs" || len(evHist.Messages[0].Images) != 1 || evHist.Messages[0].Images[0] != persistedImg {
		t.Fatalf("unexpected replayed user message: %+v", evHist.Messages[0])
	}
	if evHist.Messages[1].Role != "assistant" || evHist.Messages[1].Text != "Updated prefs." || len(evHist.Messages[1].Tools) != 1 || evHist.Messages[1].Tools[0].Status != "completed" {
		t.Fatalf("unexpected replayed assistant message: %+v", evHist.Messages[1])
	}

	// Reset clears active session: third client must receive state without history.
	sendCmd(t, conn, Command{Type: "reset"})
	for {
		ev := readEvent(t, r)
		if ev.Type == "state" && ev.SessionID == "" {
			break
		}
	}
	conn3, r3 := dialUnix(t, sock)
	defer conn3.Close()
	ev3 := readEvent(t, r3)
	if ev3.Type != "state" || ev3.SessionID != "" {
		t.Fatalf("expected empty state after reset, got %+v", ev3)
	}
	// Send status to confirm no history event was queued before it.
	sendCmd(t, conn3, Command{Type: "status"})
	ev3Next := readEvent(t, r3)
	if ev3Next.Type != "state" {
		t.Fatalf("expected state without stale history after reset, got %+v", ev3Next)
	}
}
