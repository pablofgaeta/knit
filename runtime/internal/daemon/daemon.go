package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
	"github.com/pablofgaeta/knit/runtime/internal/userstore"
)

// AgentFactory creates a connected ACP client wired to daemon callbacks.
type AgentFactory func(ctx context.Context, onUpdate acp.UpdateHandler, onPerm acp.PermissionHandler) (*acp.Client, error)

// OverlayController abstracts userstore operations for daemon overlay commands.
type OverlayController interface {
	Status() (userstore.Status, error)
	Preview(ctx context.Context) (userstore.Status, error)
	Keep(ctx context.Context, message string) (string, error)
	Undo(ctx context.Context) (string, error)
}

// Config configures the local NDJSON Unix socket daemon.
type Config struct {
	SocketPath       string
	WorkDir          string
	AuthMethod       string
	AgentFactory     AgentFactory
	Overlay          OverlayController
	OnOverlayChanged func(context.Context)
}

// Command is an NDJSON request sent by a socket client (QML shell or `knit ask`).
type Command struct {
	Type      string   `json:"type"`
	Text      string   `json:"text,omitempty"`
	Images    []string `json:"images,omitempty"`
	RequestID string   `json:"requestId,omitempty"`
	OptionID  string   `json:"optionId,omitempty"`
	Cancelled bool     `json:"cancelled,omitempty"`
	Action    string   `json:"action,omitempty"`
	Message   string   `json:"message,omitempty"`
}

// PendingPermission describes an in-flight permission prompt awaiting user input.
type PendingPermission struct {
	RequestID string                 `json:"requestId"`
	SessionID string                 `json:"sessionId"`
	ToolCall  acp.PermissionToolCall `json:"toolCall"`
	Options   []acp.PermissionOption `json:"options,omitempty"`
}

// Event is an NDJSON message broadcast by the daemon to connected clients.
type Event struct {
	Type              string                  `json:"type"`
	SessionID         string                  `json:"sessionId,omitempty"`
	Busy              bool                    `json:"busy,omitempty"`
	AgentName         string                  `json:"agentName,omitempty"`
	AgentVersion      string                  `json:"agentVersion,omitempty"`
	Previewing        bool                    `json:"previewing,omitempty"`
	ActiveSnapshot    string                  `json:"activeSnapshot,omitempty"`
	LastRecovery      string                  `json:"lastRecovery,omitempty"`
	PendingPermission *PendingPermission      `json:"pendingPermission,omitempty"`
	Update            *acp.SessionUpdate      `json:"update,omitempty"`
	RequestID         string                  `json:"requestId,omitempty"`
	ToolCall          *acp.PermissionToolCall `json:"toolCall,omitempty"`
	Options           []acp.PermissionOption  `json:"options,omitempty"`
	StopReason        string                  `json:"stopReason,omitempty"`
	Kind              string                  `json:"kind,omitempty"`
	Recovery          string                  `json:"recovery,omitempty"`
	StderrTail        string                  `json:"stderrTail,omitempty"`
	Error             string                  `json:"error,omitempty"`
}

type clientConn struct {
	conn net.Conn
	mu   sync.Mutex
}

func (c *clientConn) send(ev Event) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.conn.Write(data)
	return err
}

type permWaiter struct {
	info PendingPermission
	ch   chan acp.PermissionResponse
}

// Server hosts persistent ACP sessions over a local Unix domain socket.
type Server struct {
	cfg Config

	clientsMu sync.Mutex
	clients   map[*clientConn]struct{}

	stateMu      sync.Mutex
	agent        *acp.Client
	agentInfo    acp.AgentInfo
	sessionID    string
	busy         bool
	promptCancel context.CancelFunc
	pendingPerm  *permWaiter
	permSeq      atomic.Int64
}

// NewServer constructs a daemon Server.
func NewServer(cfg Config) *Server {
	return &Server{
		cfg:     cfg,
		clients: make(map[*clientConn]struct{}),
	}
}

// Serve listens on cfg.SocketPath until ctx is cancelled, then cleans up cleanly.
func (s *Server) Serve(ctx context.Context) error {
	if s.cfg.SocketPath == "" {
		return errors.New("daemon socket path is required")
	}
	if err := os.MkdirAll(filepath.Dir(s.cfg.SocketPath), 0o700); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}
	_ = os.Remove(s.cfg.SocketPath)

	ln, err := net.Listen("unix", s.cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.SocketPath, err)
	}
	_ = os.Chmod(s.cfg.SocketPath, 0o600)

	defer func() {
		_ = ln.Close()
		_ = os.Remove(s.cfg.SocketPath)
		s.closeAllClients()
		s.resetSession()
	}()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue
		}
		go s.handleConn(ctx, conn)
	}
}

// NotifyWatchdog broadcasts a supervisor crash-loop or recovery event to connected clients.
func (s *Server) NotifyWatchdog(kind, recovery, stderrTail string) {
	s.broadcast(Event{
		Type:       "watchdog",
		Kind:       kind,
		Recovery:   recovery,
		StderrTail: stderrTail,
	})
	s.broadcast(s.snapshotState())
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	cc := &clientConn{conn: conn}
	s.addClient(cc)
	defer func() {
		s.removeClient(cc)
		_ = conn.Close()
	}()

	_ = cc.send(s.snapshotState())

	reader := bufio.NewReaderSize(conn, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var cmd Command
			if uErr := json.Unmarshal(trimmed, &cmd); uErr != nil {
				_ = cc.send(Event{Type: "error", Error: fmt.Sprintf("invalid command: %v", uErr)})
			} else {
				s.handleCommand(ctx, cc, cmd)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				_ = cc.send(Event{Type: "error", Error: err.Error()})
			}
			return
		}
	}
}

func (s *Server) handleCommand(ctx context.Context, cc *clientConn, cmd Command) {
	switch cmd.Type {
	case "status":
		_ = cc.send(s.snapshotState())

	case "prompt":
		s.startPrompt(ctx, cc, cmd.Text, cmd.Images)

	case "cancel":
		s.cancelPrompt(ctx)

	case "permission":
		if err := s.resolvePermission(cmd.RequestID, cmd.OptionID, cmd.Cancelled); err != nil {
			_ = cc.send(Event{Type: "error", Error: err.Error()})
		}

	case "reset":
		s.resetSession()
		s.broadcast(s.snapshotState())

	case "overlay":
		if err := s.handleOverlay(ctx, cmd.Action, cmd.Message); err != nil {
			_ = cc.send(Event{Type: "error", Error: err.Error()})
			return
		}
		s.broadcast(s.snapshotState())

	default:
		_ = cc.send(Event{Type: "error", Error: fmt.Sprintf("unknown command type %q", cmd.Type)})
	}
}

func (s *Server) startPrompt(ctx context.Context, cc *clientConn, text string, images []string) {
	blocks := make([]acp.ContentBlock, 0, 1+len(images))
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, acp.TextBlock(text))
	}
	for _, imgPath := range images {
		blk, err := acp.ImageFileBlock(imgPath)
		if err != nil {
			_ = cc.send(Event{Type: "error", Error: fmt.Sprintf("attach image %s: %v", imgPath, err)})
			return
		}
		blocks = append(blocks, blk)
	}
	if len(blocks) == 0 {
		_ = cc.send(Event{Type: "error", Error: "prompt text or image is required"})
		return
	}

	s.stateMu.Lock()
	if s.busy {
		s.stateMu.Unlock()
		_ = cc.send(Event{Type: "error", Error: "a prompt is already in progress"})
		return
	}
	promptCtx, cancel := context.WithCancel(ctx)
	s.busy = true
	s.promptCancel = cancel
	s.stateMu.Unlock()

	s.broadcast(s.snapshotState())

	go func() {
		defer func() {
			s.stateMu.Lock()
			s.busy = false
			s.promptCancel = nil
			s.clearPendingPermissionLocked(acp.CancelPermission())
			s.stateMu.Unlock()
			cancel()
			s.broadcast(s.snapshotState())
		}()

		client, sessionID, err := s.ensureSession(promptCtx)
		if err != nil {
			s.broadcast(Event{Type: "prompt_done", Error: err.Error()})
			return
		}
		s.broadcast(s.snapshotState())

		res, err := client.Prompt(promptCtx, acp.PromptParams{
			SessionID: sessionID,
			Prompt:    blocks,
		})
		if err != nil {
			s.broadcast(Event{
				Type:      "prompt_done",
				SessionID: sessionID,
				Error:     err.Error(),
			})
			return
		}
		s.broadcast(Event{
			Type:       "prompt_done",
			SessionID:  sessionID,
			StopReason: res.StopReason,
		})
	}()
}

func (s *Server) ensureSession(ctx context.Context) (*acp.Client, string, error) {
	s.stateMu.Lock()
	if s.agent != nil && s.sessionID != "" {
		agent, sid := s.agent, s.sessionID
		s.stateMu.Unlock()
		return agent, sid, nil
	}
	s.stateMu.Unlock()

	factory := s.cfg.AgentFactory
	if factory == nil {
		factory = defaultAgentFactory(s.cfg.WorkDir)
	}

	client, err := factory(ctx, s.onAgentUpdate, s.onAgentPermission)
	if err != nil {
		return nil, "", err
	}

	initRes, err := client.Initialize(ctx)
	if err != nil {
		_ = client.Close()
		return nil, "", fmt.Errorf("acp initialize: %w", err)
	}

	cwd := s.cfg.WorkDir
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	sess, err := client.NewSession(ctx, acp.NewSessionParams{CWD: cwd})
	if err != nil {
		var rpcErr *acp.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == acp.ErrAuthRequiredCode && len(initRes.AuthMethods) > 0 {
			methodID := s.cfg.AuthMethod
			if methodID == "" {
				methodID = initRes.AuthMethods[0].ID
			}
			if authErr := client.Authenticate(ctx, methodID); authErr != nil {
				_ = client.Close()
				return nil, "", fmt.Errorf("acp authenticate (%s): %w", methodID, authErr)
			}
			sess, err = client.NewSession(ctx, acp.NewSessionParams{CWD: cwd})
		}
	}
	if err != nil {
		_ = client.Close()
		return nil, "", fmt.Errorf("acp session/new: %w", err)
	}

	s.stateMu.Lock()
	s.agent = client
	s.agentInfo = initRes.AgentInfo
	s.sessionID = sess.SessionID
	s.stateMu.Unlock()

	return client, sess.SessionID, nil
}

func (s *Server) cancelPrompt(ctx context.Context) {
	s.stateMu.Lock()
	agent := s.agent
	sid := s.sessionID
	cancel := s.promptCancel
	s.clearPendingPermissionLocked(acp.CancelPermission())
	s.stateMu.Unlock()

	if agent != nil && sid != "" {
		_ = agent.Cancel(ctx, sid)
	}
	if cancel != nil {
		cancel()
	}
}

func (s *Server) resetSession() {
	s.stateMu.Lock()
	agent := s.agent
	cancel := s.promptCancel
	s.agent = nil
	s.agentInfo = acp.AgentInfo{}
	s.sessionID = ""
	s.busy = false
	s.promptCancel = nil
	s.clearPendingPermissionLocked(acp.CancelPermission())
	s.stateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if agent != nil {
		_ = agent.Close()
	}
}

func (s *Server) onAgentUpdate(u acp.SessionUpdate) {
	s.broadcast(Event{
		Type:      "update",
		SessionID: u.SessionID,
		Update:    &u,
	})
}

func (s *Server) onAgentPermission(ctx context.Context, req acp.PermissionRequest) (acp.PermissionResponse, error) {
	reqID := fmt.Sprintf("perm-%d", s.permSeq.Add(1))
	ch := make(chan acp.PermissionResponse, 1)
	info := PendingPermission{
		RequestID: reqID,
		SessionID: req.SessionID,
		ToolCall:  req.ToolCall,
		Options:   req.Options,
	}

	s.stateMu.Lock()
	s.pendingPerm = &permWaiter{info: info, ch: ch}
	s.stateMu.Unlock()

	s.broadcast(Event{
		Type:      "permission_request",
		RequestID: reqID,
		SessionID: req.SessionID,
		ToolCall:  &req.ToolCall,
		Options:   req.Options,
	})
	s.broadcast(s.snapshotState())

	select {
	case resp := <-ch:
		s.broadcast(s.snapshotState())
		return resp, nil
	case <-ctx.Done():
		s.stateMu.Lock()
		if s.pendingPerm != nil && s.pendingPerm.info.RequestID == reqID {
			s.pendingPerm = nil
		}
		s.stateMu.Unlock()
		return acp.CancelPermission(), nil
	}
}

func (s *Server) resolvePermission(requestID, optionID string, cancelled bool) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if s.pendingPerm == nil {
		return errors.New("no pending permission request")
	}
	if requestID != "" && s.pendingPerm.info.RequestID != requestID {
		return fmt.Errorf("permission request %q is not active", requestID)
	}

	resp := acp.CancelPermission()
	if !cancelled && optionID != "" {
		resp = acp.SelectPermission(optionID)
	}
	s.clearPendingPermissionLocked(resp)
	return nil
}

func (s *Server) clearPendingPermissionLocked(resp acp.PermissionResponse) {
	if s.pendingPerm == nil {
		return
	}
	select {
	case s.pendingPerm.ch <- resp:
	default:
	}
	s.pendingPerm = nil
}

func (s *Server) handleOverlay(ctx context.Context, action, message string) error {
	if s.cfg.Overlay == nil {
		return errors.New("overlay controller not configured")
	}
	switch action {
	case "preview":
		if _, err := s.cfg.Overlay.Preview(ctx); err != nil {
			return err
		}
	case "keep":
		if _, err := s.cfg.Overlay.Keep(ctx, message); err != nil {
			return err
		}
	case "undo":
		if _, err := s.cfg.Overlay.Undo(ctx); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown overlay action %q", action)
	}
	if s.cfg.OnOverlayChanged != nil {
		s.cfg.OnOverlayChanged(ctx)
	}
	return nil
}

func (s *Server) snapshotState() Event {
	s.stateMu.Lock()
	ev := Event{
		Type:         "state",
		SessionID:    s.sessionID,
		Busy:         s.busy,
		AgentName:    s.agentInfo.Name,
		AgentVersion: s.agentInfo.Version,
	}
	if s.pendingPerm != nil {
		cp := s.pendingPerm.info
		ev.PendingPermission = &cp
	}
	s.stateMu.Unlock()

	if s.cfg.Overlay != nil {
		if st, err := s.cfg.Overlay.Status(); err == nil {
			ev.Previewing = st.Previewing
			ev.ActiveSnapshot = st.ActiveSnapshot
			ev.LastRecovery = st.LastRecovery
		}
	}
	return ev
}

func (s *Server) addClient(cc *clientConn) {
	s.clientsMu.Lock()
	s.clients[cc] = struct{}{}
	s.clientsMu.Unlock()
}

func (s *Server) removeClient(cc *clientConn) {
	s.clientsMu.Lock()
	delete(s.clients, cc)
	s.clientsMu.Unlock()
}

func (s *Server) closeAllClients() {
	s.clientsMu.Lock()
	conns := make([]*clientConn, 0, len(s.clients))
	for cc := range s.clients {
		conns = append(conns, cc)
	}
	s.clients = make(map[*clientConn]struct{})
	s.clientsMu.Unlock()

	for _, cc := range conns {
		_ = cc.conn.Close()
	}
}

func (s *Server) broadcast(ev Event) {
	s.clientsMu.Lock()
	conns := make([]*clientConn, 0, len(s.clients))
	for cc := range s.clients {
		conns = append(conns, cc)
	}
	s.clientsMu.Unlock()

	for _, cc := range conns {
		_ = cc.send(ev)
	}
}

func defaultAgentFactory(workDir string) AgentFactory {
	return func(_ context.Context, onUpdate acp.UpdateHandler, onPerm acp.PermissionHandler) (*acp.Client, error) {
		tr, err := acp.StartStdio(acp.DefaultCommand(), workDir, os.Stderr)
		if err != nil {
			return nil, err
		}
		client, err := acp.NewClient(acp.ClientOptions{
			Transport:    tr,
			OnUpdate:     onUpdate,
			OnPermission: onPerm,
		})
		if err != nil {
			_ = tr.Close()
			return nil, err
		}
		return client, nil
	}
}
