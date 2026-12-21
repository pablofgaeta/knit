package acp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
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

type fakePeer struct {
	r *bufio.Reader
	w io.WriteCloser
}

func newPipePair() (*pipeTransport, *fakePeer) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	return &pipeTransport{r: s2cR, w: c2sW}, &fakePeer{r: bufio.NewReader(c2sR), w: s2cW}
}

func (p *fakePeer) readMsg(t *testing.T) rpcEnvelope {
	t.Helper()
	line, err := p.r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("fake peer read: %v", err)
	}
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatalf("fake peer unmarshal %q: %v", string(line), err)
	}
	return env
}

func (p *fakePeer) writeJSON(t *testing.T, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("fake peer marshal: %v", err)
	}
	if _, err := p.w.Write(append(data, '\n')); err != nil {
		t.Fatalf("fake peer write: %v", err)
	}
}

func (p *fakePeer) close() {
	_ = p.w.Close()
}

func TestInitializeAuthenticateAndNewSession(t *testing.T) {
	tr, peer := newPipePair()
	defer peer.close()

	client, err := NewClient(ClientOptions{
		Transport:  tr,
		ClientInfo: ClientInfo{Name: "knit", Version: "0.1.0-dev"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	go func() {
		initReq := peer.readMsg(t)
		if initReq.Method != "initialize" {
			t.Errorf("got method %q, want initialize", initReq.Method)
		}
		var params InitializeParams
		if err := json.Unmarshal(initReq.Params, &params); err != nil {
			t.Errorf("unmarshal init params: %v", err)
		}
		if params.ProtocolVersion != ProtocolVersion || params.ClientInfo.Name != "knit" {
			t.Errorf("unexpected init params: %+v", params)
		}
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(initReq.ID),
			"result": map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "Fake ACP", "version": "1.0.0"},
				"agentCapabilities": map[string]any{
					"loadSession":        true,
					"promptCapabilities": map[string]any{"image": true},
				},
				"authMethods": []map[string]any{
					{"id": "oauth-personal", "name": "Google"},
				},
			},
		})

		authReq := peer.readMsg(t)
		if authReq.Method != "authenticate" {
			t.Errorf("got method %q, want authenticate", authReq.Method)
		}
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(authReq.ID),
			"result":  map[string]any{},
		})

		newReq := peer.readMsg(t)
		if newReq.Method != "session/new" {
			t.Errorf("got method %q, want session/new", newReq.Method)
		}
		var newParams map[string]any
		if err := json.Unmarshal(newReq.Params, &newParams); err != nil {
			t.Errorf("unmarshal session/new: %v", err)
		}
		if _, ok := newParams["mcpServers"].([]any); !ok {
			t.Errorf("expected mcpServers to serialize as JSON array, got %T", newParams["mcpServers"])
		}
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(newReq.ID),
			"result":  map[string]any{"sessionId": "sess_123"},
		})
	}()

	ctx := context.Background()
	initRes, err := client.Initialize(ctx)
	if err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if initRes.AgentInfo.Name != "Fake ACP" || !initRes.AgentCapabilities.PromptCapabilities.Image || len(initRes.AuthMethods) != 1 {
		t.Fatalf("unexpected initRes: %+v", initRes)
	}

	if err := client.Authenticate(ctx, "oauth-personal"); err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}

	sess, err := client.NewSession(ctx, NewSessionParams{CWD: "/tmp"})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	if sess.SessionID != "sess_123" {
		t.Fatalf("got sessionId %q, want sess_123", sess.SessionID)
	}
}

func TestPromptStreamsUpdatesAndMultimodalImages(t *testing.T) {
	imgPath := filepath.Join(t.TempDir(), "sample.png")
	rawPNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}
	if err := os.WriteFile(imgPath, rawPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	imgBlock, err := ImageFileBlock(imgPath)
	if err != nil {
		t.Fatalf("ImageFileBlock failed: %v", err)
	}
	if imgBlock.Type != "image" || imgBlock.MimeType != "image/png" || imgBlock.Data != base64.StdEncoding.EncodeToString(rawPNG) {
		t.Fatalf("unexpected image block: %+v", imgBlock)
	}

	tr, peer := newPipePair()
	defer peer.close()

	var mu sync.Mutex
	var updates []SessionUpdate

	client, err := NewClient(ClientOptions{
		Transport: tr,
		OnUpdate: func(u SessionUpdate) {
			mu.Lock()
			updates = append(updates, u)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	go func() {
		req := peer.readMsg(t)
		if req.Method != "session/prompt" {
			t.Errorf("got method %q, want session/prompt", req.Method)
		}
		var params PromptParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			t.Errorf("unmarshal prompt params: %v", err)
		}
		if len(params.Prompt) != 2 || params.Prompt[1].Type != "image" {
			t.Errorf("expected text + image blocks, got %+v", params.Prompt)
		}

		// Nested ACP v1 update format.
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": "sess_1",
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "Hello "},
				},
			},
		})
		// Flat update format.
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId":     "sess_1",
				"sessionUpdate": "tool_call",
				"toolCallId":    "tc_1",
				"title":         "Edit draft/prefs.json",
				"kind":          "edit",
				"status":        "in_progress",
			},
		})
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(req.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
	}()

	res, err := client.Prompt(context.Background(), PromptParams{
		SessionID: "sess_1",
		Prompt:    []ContentBlock{TextBlock("Make the bar warmer"), imgBlock},
	})
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if res.StopReason != "end_turn" {
		t.Fatalf("got stopReason %q, want end_turn", res.StopReason)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(updates) != 2 {
		t.Fatalf("got %d updates, want 2", len(updates))
	}
	if updates[0].Kind != "agent_message_chunk" || updates[0].Content == nil || updates[0].Content.Text != "Hello " {
		t.Fatalf("unexpected first update: %+v", updates[0])
	}
	if updates[1].Kind != "tool_call" || updates[1].ToolCallID != "tc_1" || updates[1].Title != "Edit draft/prefs.json" {
		t.Fatalf("unexpected second update: %+v", updates[1])
	}
}

func TestPermissionRequestHandledConcurrentlyWithoutDeadlock(t *testing.T) {
	tr, peer := newPipePair()
	defer peer.close()

	allowCh := make(chan struct{})
	updateReceived := make(chan SessionUpdate, 1)

	client, err := NewClient(ClientOptions{
		Transport: tr,
		OnUpdate: func(u SessionUpdate) {
			updateReceived <- u
		},
		OnPermission: func(ctx context.Context, req PermissionRequest) (PermissionResponse, error) {
			select {
			case <-allowCh:
				return SelectPermission("allow_once"), nil
			case <-ctx.Done():
				return CancelPermission(), ctx.Err()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	go func() {
		promptReq := peer.readMsg(t)

		// Ask client for permission.
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      99,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess_1",
				"toolCall":  map[string]any{"toolCallId": "tc_perm", "title": "Write widget"},
				"options": []map[string]any{
					{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
					{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
				},
			},
		})

		// Stream a notification while permission is still pending to prove reader loop isn't blocked.
		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": "sess_1",
				"update": map[string]any{
					"sessionUpdate": "agent_thought_chunk",
					"content":       map[string]any{"type": "text", "text": "waiting for approval"},
				},
			},
		})

		permResp := peer.readMsg(t)
		var decoded PermissionResponse
		if err := json.Unmarshal(permResp.Result, &decoded); err != nil {
			t.Errorf("unmarshal permission response: %v", err)
		}
		if decoded.Outcome.Outcome != "selected" || decoded.Outcome.OptionID != "allow_once" {
			t.Errorf("unexpected permission response: %+v", decoded)
		}

		peer.writeJSON(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(promptReq.ID),
			"result":  map[string]any{"stopReason": "end_turn"},
		})
	}()

	doneCh := make(chan error, 1)
	go func() {
		_, err := client.Prompt(context.Background(), PromptParams{
			SessionID: "sess_1",
			Prompt:    []ContentBlock{TextBlock("Add widget")},
		})
		doneCh <- err
	}()

	select {
	case u := <-updateReceived:
		if u.Kind != "agent_thought_chunk" {
			t.Fatalf("unexpected update while permission pending: %+v", u)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for update while permission was pending (reader loop deadlocked)")
	}

	close(allowCh)

	if err := <-doneCh; err != nil {
		t.Fatalf("prompt failed: %v", err)
	}
}

func TestCancelSendsNotification(t *testing.T) {
	tr, peer := newPipePair()
	defer peer.close()

	client, err := NewClient(ClientOptions{Transport: tr})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	done := make(chan rpcEnvelope, 1)
	go func() {
		done <- peer.readMsg(t)
	}()

	if err := client.Cancel(context.Background(), "sess_cancel"); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}

	msg := <-done
	if msg.Method != "session/cancel" || len(msg.ID) != 0 {
		t.Fatalf("expected notification session/cancel with no id, got %+v", msg)
	}
	var params CancelParams
	if err := json.Unmarshal(msg.Params, &params); err != nil || params.SessionID != "sess_cancel" {
		t.Fatalf("unexpected cancel params: %s", string(msg.Params))
	}
}

func TestUnknownServerRequestReturnsMethodNotFound(t *testing.T) {
	tr, peer := newPipePair()
	defer peer.close()

	client, err := NewClient(ClientOptions{Transport: tr})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	peer.writeJSON(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      77,
		"method":  "fs/read_text_file",
		"params":  map[string]any{"path": "/etc/hosts"},
	})

	resp := peer.readMsg(t)
	if resp.Error == nil || resp.Error.Code != ErrMethodNotFoundCode {
		t.Fatalf("expected method-not-found error, got %+v", resp)
	}
}

func TestDefaultCommandUsesEnvOverrideOrAgy(t *testing.T) {
	t.Setenv("KNIT_AGENT_CMD", "")
	if got := DefaultCommand(); !reflect.DeepEqual(got, []string{"agy", "acp"}) {
		t.Fatalf("got %v, want [agy acp]", got)
	}

	t.Setenv("KNIT_AGENT_CMD", "claude-code --acp")
	if got := DefaultCommand(); !reflect.DeepEqual(got, []string{"claude-code", "--acp"}) {
		t.Fatalf("got %v, want [claude-code --acp]", got)
	}
}
