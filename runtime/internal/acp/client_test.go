package acp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

func (p *fakePeer) readMsg() (rpcEnvelope, error) {
	line, err := p.r.ReadBytes('\n')
	if err != nil {
		return rpcEnvelope{}, err
	}
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return rpcEnvelope{}, fmt.Errorf("unmarshal %q: %w", string(line), err)
	}
	return env, nil
}

func TestPermissionRequestUnmarshalsLocations(t *testing.T) {
	raw := `{
		"sessionId": "sess_1",
		"toolCall": {
			"toolCallId": "tc_1",
			"title": "Edit Clock.qml",
			"kind": "edit",
			"locations": [{"path": "/home/u/.local/share/knit/draft/widgets/Clock.qml", "line": 12}]
		},
		"options": [{"optionId": "allow-1", "name": "Allow once", "kind": "allow_once"}]
	}`
	var req PermissionRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(req.ToolCall.Locations) != 1 || req.ToolCall.Locations[0].Path != "/home/u/.local/share/knit/draft/widgets/Clock.qml" || req.ToolCall.Locations[0].Line != 12 {
		t.Fatalf("unexpected locations: %+v", req.ToolCall.Locations)
	}
}

func (p *fakePeer) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = p.w.Write(append(data, '\n'))
	return err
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
		initReq, err := peer.readMsg()
		if err != nil {
			t.Errorf("read init: %v", err)
			return
		}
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
		_ = peer.writeJSON(map[string]any{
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

		authReq, err := peer.readMsg()
		if err != nil {
			t.Errorf("read auth: %v", err)
			return
		}
		if authReq.Method != "authenticate" {
			t.Errorf("got method %q, want authenticate", authReq.Method)
		}
		_ = peer.writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(authReq.ID),
			"result":  map[string]any{},
		})

		newReq, err := peer.readMsg()
		if err != nil {
			t.Errorf("read session/new: %v", err)
			return
		}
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
		_ = peer.writeJSON(map[string]any{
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

func TestPromptStreamsUpdatesArrayToolContentAndLargePayloads(t *testing.T) {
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

	largeText := strings.Repeat("A", 128*1024)

	go func() {
		req, err := peer.readMsg()
		if err != nil {
			t.Errorf("read prompt: %v", err)
			return
		}
		var params PromptParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			t.Errorf("unmarshal prompt params: %v", err)
		}
		if len(params.Prompt) != 2 || params.Prompt[1].Type != "image" {
			t.Errorf("expected text + image blocks, got %+v", params.Prompt)
		}

		// Nested ACP v1 update with >64 KiB payload.
		_ = peer.writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": "sess_1",
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": largeText},
				},
			},
		})
		// ACP v1 tool_call_update carrying array `content` (diffs) must NOT be dropped.
		_ = peer.writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": "sess_1",
				"update": map[string]any{
					"sessionUpdate": "tool_call_update",
					"toolCallId":    "tc_1",
					"title":         "Edit draft/prefs.json",
					"kind":          "edit",
					"status":        "completed",
					"content": []map[string]any{
						{"type": "diff", "path": "draft/prefs.json", "newText": "{}"},
					},
				},
			},
		})
		_ = peer.writeJSON(map[string]any{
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
	if updates[0].Kind != "agent_message_chunk" || updates[0].Content == nil || len(updates[0].Content.Text) != len(largeText) {
		t.Fatalf("unexpected first update length")
	}
	if updates[1].Kind != "tool_call_update" || updates[1].ToolCallID != "tc_1" || updates[1].Status != "completed" {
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
		promptReq, err := peer.readMsg()
		if err != nil {
			t.Errorf("read prompt: %v", err)
			return
		}

		_ = peer.writeJSON(map[string]any{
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

		_ = peer.writeJSON(map[string]any{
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

		permResp, err := peer.readMsg()
		if err != nil {
			t.Errorf("read perm resp: %v", err)
			return
		}
		var decoded PermissionResponse
		if err := json.Unmarshal(permResp.Result, &decoded); err != nil {
			t.Errorf("unmarshal permission response: %v", err)
		}
		if decoded.Outcome.Outcome != "selected" || decoded.Outcome.OptionID != "allow_once" {
			t.Errorf("unexpected permission response: %+v", decoded)
		}

		_ = peer.writeJSON(map[string]any{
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
		if msg, err := peer.readMsg(); err == nil {
			done <- msg
		}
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

	_ = peer.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      77,
		"method":  "fs/read_text_file",
		"params":  map[string]any{"path": "/etc/hosts"},
	})

	resp, err := peer.readMsg()
	if err != nil {
		t.Fatalf("read error resp: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != ErrMethodNotFoundCode {
		t.Fatalf("expected method-not-found error, got %+v", resp)
	}
}

func TestStdioTransportDeliversTrailingResponseOnFastExit(t *testing.T) {
	if os.Getenv("KNIT_ACP_HELPER") == "1" {
		r := bufio.NewReader(os.Stdin)
		line, err := r.ReadBytes('\n')
		if err != nil {
			os.Exit(1)
		}
		var env rpcEnvelope
		_ = json.Unmarshal(line, &env)
		out, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(env.ID),
			"result":  map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "Helper"}},
		})
		_, _ = os.Stdout.Write(append(out, '\n'))
		os.Exit(0)
	}

	t.Setenv("KNIT_ACP_HELPER", "1")
	tr, err := StartStdio([]string{os.Args[0], "-test.run=TestStdioTransportDeliversTrailingResponseOnFastExit"}, "", io.Discard)
	if err != nil {
		t.Fatalf("StartStdio failed: %v", err)
	}
	client, err := NewClient(ClientOptions{Transport: tr})
	if err != nil {
		_ = tr.Close()
		t.Fatal(err)
	}
	defer client.Close()

	res, err := client.Initialize(context.Background())
	if err != nil {
		t.Fatalf("Initialize failed on fast-exiting helper: %v", err)
	}
	if res.AgentInfo.Name != "Helper" {
		t.Fatalf("unexpected agentInfo: %+v", res.AgentInfo)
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

func TestNewSessionDecodesModesAndApplyPreferredMode(t *testing.T) {
	t.Run("sets advertised mode", func(t *testing.T) {
		tr, peer := newPipePair()
		defer peer.close()

		client, err := NewClient(ClientOptions{Transport: tr})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		var gotMode SetSessionModeParams
		go func() {
			newReq, err := peer.readMsg()
			if err != nil {
				t.Errorf("read session/new: %v", err)
				return
			}
			_ = peer.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(newReq.ID),
				"result": map[string]any{
					"sessionId": "sess_mode",
					"modes": map[string]any{
						"currentModeId": "default",
						"availableModes": []map[string]any{
							{"id": "default", "name": "Default"},
							{"id": "auto", "name": "Auto"},
						},
					},
				},
			})

			setReq, err := peer.readMsg()
			if err != nil {
				t.Errorf("read session/set_mode: %v", err)
				return
			}
			if setReq.Method != "session/set_mode" {
				t.Errorf("method = %q, want session/set_mode", setReq.Method)
			}
			_ = json.Unmarshal(setReq.Params, &gotMode)
			_ = peer.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(setReq.ID),
				"result":  map[string]any{},
			})
		}()

		ctx := context.Background()
		sess, err := client.NewSession(ctx, NewSessionParams{CWD: "/tmp"})
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		if sess.Modes == nil || sess.Modes.CurrentModeID != "default" || len(sess.Modes.AvailableModes) != 2 {
			t.Fatalf("unexpected modes: %+v", sess.Modes)
		}
		if err := client.ApplyPreferredMode(ctx, sess, "AUTO"); err != nil {
			t.Fatalf("ApplyPreferredMode: %v", err)
		}
		if gotMode.SessionID != "sess_mode" || gotMode.ModeID != "auto" {
			t.Fatalf("got set_mode params %+v, want {sess_mode auto}", gotMode)
		}
	})

	t.Run("skips when already active or unadvertised and ignores method not found", func(t *testing.T) {
		tr, peer := newPipePair()
		defer peer.close()

		client, err := NewClient(ClientOptions{Transport: tr})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		ctx := context.Background()
		sess := &NewSessionResult{
			SessionID: "sess_1",
			Modes: &SessionModeState{
				CurrentModeID: "auto",
				AvailableModes: []SessionMode{
					{ID: "default", Name: "Default"},
					{ID: "auto", Name: "Auto"},
				},
			},
		}
		// Already active -> no RPC sent.
		if err := client.ApplyPreferredMode(ctx, sess, "auto"); err != nil {
			t.Fatalf("already active returned error: %v", err)
		}
		// Unadvertised -> no RPC sent.
		if err := client.ApplyPreferredMode(ctx, sess, "yolo"); err != nil {
			t.Fatalf("unadvertised returned error: %v", err)
		}
		// Method not found (-32601) -> ignored cleanly.
		sess.Modes.CurrentModeID = "default"
		go func() {
			req, err := peer.readMsg()
			if err != nil {
				return
			}
			_ = peer.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"error":   map[string]any{"code": ErrMethodNotFoundCode, "message": "method not found"},
			})
		}()
		if err := client.ApplyPreferredMode(ctx, sess, "auto"); err != nil {
			t.Fatalf("method not found should be ignored, got %v", err)
		}
	})
}

func TestNewSessionDecodesModelsAndApplyPreferredModel(t *testing.T) {
	t.Run("sets advertised model", func(t *testing.T) {
		tr, peer := newPipePair()
		defer peer.close()

		client, err := NewClient(ClientOptions{Transport: tr})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		var gotModel SetSessionModelParams
		go func() {
			newReq, err := peer.readMsg()
			if err != nil {
				t.Errorf("read session/new: %v", err)
				return
			}
			_ = peer.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(newReq.ID),
				"result": map[string]any{
					"sessionId": "sess_model",
					"models": map[string]any{
						"currentModelId": "gemini-4-neon-high",
						"availableModels": []map[string]any{
							{"modelId": "gemini-4-neon-high", "name": "Gemini Neon (High)"},
							{"modelId": "gemini-helium-medium", "name": "Gemini Helium (Medium)"},
						},
					},
				},
			})

			setReq, err := peer.readMsg()
			if err != nil {
				t.Errorf("read session/set_model: %v", err)
				return
			}
			if setReq.Method != "session/set_model" {
				t.Errorf("method = %q, want session/set_model", setReq.Method)
			}
			_ = json.Unmarshal(setReq.Params, &gotModel)
			_ = peer.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(setReq.ID),
				"result":  map[string]any{},
			})
		}()

		ctx := context.Background()
		sess, err := client.NewSession(ctx, NewSessionParams{CWD: "/tmp"})
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		if sess.Models == nil || sess.Models.CurrentModelID != "gemini-4-neon-high" || len(sess.Models.AvailableModels) != 2 {
			t.Fatalf("unexpected models: %+v", sess.Models)
		}
		if err := client.ApplyPreferredModel(ctx, sess, "GEMINI-HELIUM-MEDIUM"); err != nil {
			t.Fatalf("ApplyPreferredModel: %v", err)
		}
		if gotModel.SessionID != "sess_model" || gotModel.ModelID != "gemini-helium-medium" {
			t.Fatalf("got set_model params %+v, want {sess_model gemini-helium-medium}", gotModel)
		}
	})

	t.Run("skips when already active or unadvertised and ignores method not found", func(t *testing.T) {
		tr, peer := newPipePair()
		defer peer.close()

		client, err := NewClient(ClientOptions{Transport: tr})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		ctx := context.Background()
		sess := &NewSessionResult{
			SessionID: "sess_1",
			Models: &SessionModelState{
				CurrentModelID: "gemini-helium-medium",
				AvailableModels: []SessionModel{
					{ModelID: "gemini-4-neon-high", Name: "Gemini Neon (High)"},
					{ModelID: "gemini-helium-medium", Name: "Gemini Helium (Medium)"},
				},
			},
		}
		if err := client.ApplyPreferredModel(ctx, sess, "gemini-helium-medium"); err != nil {
			t.Fatalf("already active returned error: %v", err)
		}
		if err := client.ApplyPreferredModel(ctx, sess, "unknown-model"); err != nil {
			t.Fatalf("unadvertised returned error: %v", err)
		}
		sess.Models.CurrentModelID = "gemini-4-neon-high"
		go func() {
			req, err := peer.readMsg()
			if err != nil {
				return
			}
			_ = peer.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"error":   map[string]any{"code": ErrMethodNotFoundCode, "message": "method not found"},
			})
		}()
		if err := client.ApplyPreferredModel(ctx, sess, "gemini-helium-medium"); err != nil {
			t.Fatalf("method not found should be ignored, got %v", err)
		}
	})
}
