package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
)

// UpdateHandler receives streaming session/update notifications.
type UpdateHandler func(SessionUpdate)

// PermissionHandler resolves server-initiated session/request_permission calls.
type PermissionHandler func(ctx context.Context, req PermissionRequest) (PermissionResponse, error)

// ClientOptions configures an ACP JSON-RPC 2.0 client.
type ClientOptions struct {
	Transport    Transport
	ClientInfo   ClientInfo
	OnUpdate     UpdateHandler
	OnPermission PermissionHandler
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcOutgoingRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcOutgoingNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcOutgoingResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcResult struct {
	raw json.RawMessage
	err error
}

// Client speaks ACP (JSON-RPC 2.0 NDJSON) over a Transport.
type Client struct {
	transport    Transport
	clientInfo   ClientInfo
	onUpdate     UpdateHandler
	onPermission PermissionHandler

	ctx    context.Context
	cancel context.CancelFunc

	writeMu   sync.Mutex
	pendingMu sync.Mutex
	closed    bool
	pending   map[int64]chan rpcResult
	nextID    atomic.Int64

	reqWG     sync.WaitGroup
	done      chan struct{}
	closeOnce sync.Once
	readErr   error
}

// NewClient constructs a Client and starts its background reader loop.
func NewClient(opts ClientOptions) (*Client, error) {
	if opts.Transport == nil {
		return nil, errors.New("acp transport is required")
	}
	info := opts.ClientInfo
	if info.Name == "" {
		info.Name = "knit"
	}
	if info.Version == "" {
		info.Version = "0.1.0-dev"
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{
		transport:    opts.Transport,
		clientInfo:   info,
		onUpdate:     opts.OnUpdate,
		onPermission: opts.OnPermission,
		ctx:          ctx,
		cancel:       cancel,
		pending:      make(map[int64]chan rpcResult),
		done:         make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Done returns a channel that is closed when the underlying transport reader exits.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Initialize negotiates ACP protocol capabilities with the agent.
func (c *Client) Initialize(ctx context.Context) (*InitializeResult, error) {
	params := InitializeParams{
		ProtocolVersion:    ProtocolVersion,
		ClientInfo:         c.clientInfo,
		ClientCapabilities: map[string]any{},
	}
	var res InitializeResult
	if err := c.call(ctx, "initialize", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Authenticate authenticates with the agent using an advertised auth method ID.
func (c *Client) Authenticate(ctx context.Context, methodID string) error {
	if methodID == "" {
		return errors.New("auth methodId is required")
	}
	return c.call(ctx, "authenticate", AuthenticateParams{MethodID: methodID}, nil)
}

// NewSession starts a new ACP conversation session in the given working directory.
func (c *Client) NewSession(ctx context.Context, params NewSessionParams) (*NewSessionResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []MCPServer{}
	}
	var res NewSessionResult
	if err := c.call(ctx, "session/new", params, &res); err != nil {
		return nil, err
	}
	if res.SessionID == "" {
		return nil, errors.New("acp session/new returned empty sessionId")
	}
	return &res, nil
}

// LoadSession resumes an existing ACP session if supported by the agent.
func (c *Client) LoadSession(ctx context.Context, params LoadSessionParams) error {
	if params.MCPServers == nil {
		params.MCPServers = []MCPServer{}
	}
	return c.call(ctx, "session/load", params, nil)
}

// SetMode switches the active ACP session mode via session/set_mode.
func (c *Client) SetMode(ctx context.Context, sessionID, modeID string) error {
	if sessionID == "" {
		return errors.New("sessionId is required")
	}
	if strings.TrimSpace(modeID) == "" {
		return errors.New("modeId is required")
	}
	return c.call(ctx, "session/set_mode", SetSessionModeParams{
		SessionID: sessionID,
		ModeID:    strings.TrimSpace(modeID),
	}, nil)
}

// ApplyPreferredMode requests modeID via session/set_mode when the agent advertised
// it in session/new. Servers that do not advertise modes, do not offer modeID, already
// run in modeID, or return JSON-RPC method-not-found are treated as clean no-ops.
func (c *Client) ApplyPreferredMode(ctx context.Context, sess *NewSessionResult, modeID string) error {
	want := strings.TrimSpace(modeID)
	if want == "" || sess == nil || sess.Modes == nil {
		return nil
	}
	canonical, ok := sess.Modes.FindMode(want)
	if !ok {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(sess.Modes.CurrentModeID), canonical) {
		return nil
	}
	err := c.SetMode(ctx, sess.SessionID, canonical)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == ErrMethodNotFoundCode {
			return nil
		}
		return err
	}
	return nil
}

// SetModel switches the active ACP session model via session/set_model.
func (c *Client) SetModel(ctx context.Context, sessionID, modelID string) error {
	if sessionID == "" {
		return errors.New("sessionId is required")
	}
	if strings.TrimSpace(modelID) == "" {
		return errors.New("modelId is required")
	}
	return c.call(ctx, "session/set_model", SetSessionModelParams{
		SessionID: sessionID,
		ModelID:   strings.TrimSpace(modelID),
	}, nil)
}

// ApplyPreferredModel requests modelID via session/set_model when the agent advertised
// it in session/new. Servers that do not advertise models, do not offer modelID, already
// run modelID, or return JSON-RPC method-not-found are treated as clean no-ops.
func (c *Client) ApplyPreferredModel(ctx context.Context, sess *NewSessionResult, modelID string) error {
	want := strings.TrimSpace(modelID)
	if want == "" || sess == nil || sess.Models == nil {
		return nil
	}
	canonical, ok := sess.Models.FindModel(want)
	if !ok {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(sess.Models.CurrentModelID), canonical) {
		return nil
	}
	err := c.SetModel(ctx, sess.SessionID, canonical)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == ErrMethodNotFoundCode {
			return nil
		}
		return err
	}
	return nil
}

// Prompt sends a user turn (text and/or image blocks) and blocks until the turn completes.
func (c *Client) Prompt(ctx context.Context, params PromptParams) (*PromptResult, error) {
	if params.SessionID == "" {
		return nil, errors.New("sessionId is required")
	}
	if len(params.Prompt) == 0 {
		return nil, errors.New("prompt must contain at least one content block")
	}
	var res PromptResult
	if err := c.call(ctx, "session/prompt", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Cancel sends a session/cancel notification to interrupt an in-flight turn.
func (c *Client) Cancel(_ context.Context, sessionID string) error {
	if sessionID == "" {
		return errors.New("sessionId is required")
	}
	return c.writeJSON(rpcOutgoingNotification{
		JSONRPC: "2.0",
		Method:  "session/cancel",
		Params:  CancelParams{SessionID: sessionID},
	})
}

// Close shuts down the transport, unblocks waiting callers, and waits for handler goroutines.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.cancel()
		err = c.transport.Close()
		<-c.done
		c.reqWG.Wait()
	})
	return err
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	ch := make(chan rpcResult, 1)

	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return errors.New("acp client closed")
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()

	req := rpcOutgoingRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	if err := c.writeJSON(req); err != nil {
		c.removePending(id)
		return err
	}

	select {
	case <-ctx.Done():
		c.removePending(id)
		return ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if out != nil && len(res.raw) > 0 {
			if err := json.Unmarshal(res.raw, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-c.done:
		select {
		case res := <-ch:
			if res.err != nil {
				return res.err
			}
			if out != nil && len(res.raw) > 0 {
				if err := json.Unmarshal(res.raw, out); err != nil {
					return fmt.Errorf("decode %s result: %w", method, err)
				}
			}
			return nil
		default:
			return errors.New("acp client closed")
		}
	}
}

func (c *Client) removePending(id int64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

func (c *Client) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.transport.Write(data)
	return err
}

func (c *Client) readLoop() {
	defer c.shutdownPending()

	reader := bufio.NewReaderSize(c.transport, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			c.handleLine(trimmed)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				c.readErr = err
			}
			return
		}
	}
}

func (c *Client) handleLine(line []byte) {
	var msg rpcEnvelope
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}

	hasID := len(bytes.TrimSpace(msg.ID)) > 0 && string(bytes.TrimSpace(msg.ID)) != "null"

	switch {
	case msg.Method == "" && hasID:
		c.handleResponse(msg)
	case msg.Method != "" && !hasID:
		c.handleNotification(msg)
	case msg.Method != "" && hasID:
		// Dispatch server-initiated requests concurrently so user approval never blocks reading.
		c.reqWG.Add(1)
		go func() {
			defer c.reqWG.Done()
			c.handleServerRequest(msg)
		}()
	}
}

func (c *Client) handleResponse(msg rpcEnvelope) {
	var id int64
	if err := json.Unmarshal(msg.ID, &id); err != nil {
		return
	}

	c.pendingMu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()

	if !ok {
		return
	}
	if msg.Error != nil {
		ch <- rpcResult{err: msg.Error}
		return
	}
	ch <- rpcResult{raw: msg.Result}
}

func (c *Client) handleNotification(msg rpcEnvelope) {
	if msg.Method != "session/update" || c.onUpdate == nil {
		return
	}
	upd, err := parseSessionUpdate(msg.Params)
	if err != nil {
		return
	}
	c.onUpdate(upd)
}

func (c *Client) handleServerRequest(msg rpcEnvelope) {
	if msg.Method != "session/request_permission" {
		_ = c.writeJSON(rpcOutgoingResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error: &RPCError{
				Code:    ErrMethodNotFoundCode,
				Message: fmt.Sprintf("method not found: %s", msg.Method),
			},
		})
		return
	}

	var req PermissionRequest
	if err := json.Unmarshal(msg.Params, &req); err != nil {
		_ = c.writeJSON(rpcOutgoingResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error: &RPCError{
				Code:    -32602,
				Message: fmt.Sprintf("invalid permission params: %v", err),
			},
		})
		return
	}

	resp := CancelPermission()
	if c.onPermission != nil {
		r, err := c.onPermission(c.ctx, req)
		if err != nil {
			_ = c.writeJSON(rpcOutgoingResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error: &RPCError{
					Code:    -32001,
					Message: err.Error(),
				},
			})
			return
		}
		resp = r
	}

	_ = c.writeJSON(rpcOutgoingResponse{
		JSONRPC: "2.0",
		ID:      msg.ID,
		Result:  resp,
	})
}

func (c *Client) shutdownPending() {
	c.cancel()
	err := c.readErr
	if err == nil {
		err = io.EOF
	}
	c.pendingMu.Lock()
	c.closed = true
	for id, ch := range c.pending {
		ch <- rpcResult{err: fmt.Errorf("acp transport closed: %w", err)}
		delete(c.pending, id)
	}
	close(c.done)
	c.pendingMu.Unlock()
}
