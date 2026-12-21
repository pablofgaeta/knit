package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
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

func newFakeACPFactory(t *testing.T, handler func(srv *fakeACPServer)) AgentFactory {
	t.Helper()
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

func (s *fakeACPServer) read(t *testing.T) rpcMsg {
	t.Helper()
	line, err := s.r.ReadBytes('\n')
	if err != nil {
		return rpcMsg{}
	}
	var m rpcMsg
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("fakeACPServer unmarshal: %v", err)
	}
	return m
}

func (s *fakeACPServer) write(t *testing.T, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("fakeACPServer marshal: %v", err)
	}
	_, _ = s.w.Write(append(data, '\n'))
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
	sock := filepath.Join(t.TempDir(), "knit.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	factory := newFakeACPFactory(t, func(srv *fakeACPServer) {
		initReq := srv.read(t)
		srv.write(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(initReq.ID),
			"result": map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "TestAgent", "version": "1.0"},
			},
		})
		newReq := srv.read(t)
		srv.write(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(newReq.ID),
			"result":  map[string]any{"sessionId": "sess_persistent"},
		})
		promptReq := srv.read(t)
		srv.write(t, map[string]any{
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
		srv.write(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		// Keep pipe open until client closes.
		_ = srv.read(t)
	})

	srv := NewServer(Config{
		SocketPath:   sock,
		WorkDir:      t.TempDir(),
		AgentFactory: factory,
	})
	go func() { _ = srv.Serve(ctx) }()

	// Client 1 connects, sends prompt, receives update and prompt_done.
	c1, r1 := dialUnix(t, sock)
	initEv := readEvent(t, r1)
	if initEv.Type != "state" || initEv.SessionID != "" {
		t.Fatalf("unexpected initial state: %+v", initEv)
	}

	sendCmd(t, c1, Command{Type: "prompt", Text: "Make bar softer"})

	gotUpdate := false
	gotDone := false
	for !gotDone {
		ev := readEvent(t, r1)
		switch ev.Type {
		case "update":
			if ev.Update != nil && ev.Update.Content != nil && ev.Update.Content.Text == "Done!" {
				gotUpdate = true
			}
		case "prompt_done":
			if ev.Error != "" || ev.StopReason != "end_turn" {
				t.Fatalf("unexpected prompt_done: %+v", ev)
			}
			gotDone = true
		}
	}
	if !gotUpdate {
		t.Fatal("expected streamed update before prompt_done")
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

func TestServePermissionRoundTrip(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "knit.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	factory := newFakeACPFactory(t, func(srv *fakeACPServer) {
		initReq := srv.read(t)
		srv.write(t, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(initReq.ID), "result": map[string]any{"protocolVersion": 1}})
		newReq := srv.read(t)
		srv.write(t, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(newReq.ID), "result": map[string]any{"sessionId": "sess_perm"}})

		promptReq := srv.read(t)
		srv.write(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      42,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess_perm",
				"toolCall":  map[string]any{"toolCallId": "tc_1", "title": "Write widget"},
				"options":   []map[string]any{{"optionId": "allow_once", "name": "Allow once"}},
			},
		})

		permResp := srv.read(t)
		var decoded acp.PermissionResponse
		if err := json.Unmarshal(permResp.Result, &decoded); err != nil || decoded.Outcome.OptionID != "allow_once" {
			t.Errorf("unexpected permission response: %s", string(permResp.Result))
		}

		srv.write(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
		_ = srv.read(t)
	})

	srv := NewServer(Config{SocketPath: sock, WorkDir: t.TempDir(), AgentFactory: factory})
	go func() { _ = srv.Serve(ctx) }()

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	sendCmd(t, conn, Command{Type: "prompt", Text: "Write a clock widget"})

	for {
		ev := readEvent(t, r)
		if ev.Type == "permission_request" {
			sendCmd(t, conn, Command{
				Type:      "permission",
				RequestID: ev.RequestID,
				OptionID:  "allow_once",
			})
		}
		if ev.Type == "prompt_done" {
			if ev.Error != "" || ev.StopReason != "end_turn" {
				t.Fatalf("unexpected prompt_done: %+v", ev)
			}
			return
		}
	}
}

func TestServeAutoAuthenticatesOnAuthRequired(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "knit.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	factory := newFakeACPFactory(t, func(srv *fakeACPServer) {
		initReq := srv.read(t)
		srv.write(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(initReq.ID),
			"result": map[string]any{
				"protocolVersion": 1,
				"authMethods":     []map[string]any{{"id": "oauth-personal", "name": "Google"}},
			},
		})
		// First session/new fails with -32000 Auth required.
		firstNew := srv.read(t)
		srv.write(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(firstNew.ID),
			"error":   map[string]any{"code": acp.ErrAuthRequiredCode, "message": "Authentication required"},
		})
		// Expect authenticate.
		authReq := srv.read(t)
		if authReq.Method != "authenticate" {
			t.Errorf("expected authenticate, got %q", authReq.Method)
		}
		srv.write(t, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(authReq.ID), "result": map[string]any{}})
		// Retry session/new succeeds.
		secondNew := srv.read(t)
		srv.write(t, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(secondNew.ID), "result": map[string]any{"sessionId": "sess_authed"}})
		promptReq := srv.read(t)
		srv.write(t, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(promptReq.ID), "result": map[string]any{"stopReason": "end_turn"}})
		_ = srv.read(t)
	})

	srv := NewServer(Config{SocketPath: sock, WorkDir: t.TempDir(), AgentFactory: factory})
	go func() { _ = srv.Serve(ctx) }()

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

func TestServeWatchdogEventBroadcast(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "knit.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewServer(Config{SocketPath: sock, WorkDir: t.TempDir()})
	go func() { _ = srv.Serve(ctx) }()

	conn, r := dialUnix(t, sock)
	defer conn.Close()
	_ = readEvent(t, r) // initial state

	srv.NotifyWatchdog("recovered", "reverted-preview -> snap-1", "SyntaxError in widget.qml")

	ev := readEvent(t, r)
	if ev.Type != "watchdog" || ev.Kind != "recovered" || ev.Recovery != "reverted-preview -> snap-1" {
		t.Fatalf("unexpected watchdog event: %+v", ev)
	}
}
