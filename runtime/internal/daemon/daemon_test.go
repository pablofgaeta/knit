package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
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

	sock := startTestServer(t, Config{AgentFactory: factory})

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

	// Healthy client drains concurrently so its queue never overflows while slow never reads.
	healthy, r := dialUnix(t, sock)
	defer healthy.Close()
	_ = readEvent(t, r) // initial state

	const totalFlood = clientOutQueueSize + 20
	gotCh := make(chan Event, 1)
	go func() {
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var ev Event
			if json.Unmarshal(line, &ev) == nil && ev.Type == "watchdog" {
				select {
				case gotCh <- ev:
				default:
				}
			}
		}
	}()

	for i := 0; i < totalFlood; i++ {
		srv.NotifyWatchdog("recovered", "reverted-preview -> snap-1", "SyntaxError in widget.qml")
	}

	select {
	case ev := <-gotCh:
		if ev.Type != "watchdog" || ev.Kind != "recovered" || ev.Recovery != "reverted-preview -> snap-1" {
			t.Fatalf("unexpected watchdog event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watchdog event on healthy client")
	}
}
