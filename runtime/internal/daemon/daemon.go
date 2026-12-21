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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
	"github.com/pablofgaeta/knit/runtime/internal/userstore"
)

const (
	maxCommandLineBytes  = 1 << 20 // 1 MiB
	clientOutQueueSize   = 128
	clientWriteTimeout   = 2 * time.Second
	cancelGraceTimeout   = 5 * time.Second
	staleSocketProbeWait = 200 * time.Millisecond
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
	Type               string                  `json:"type"`
	SessionID          string                  `json:"sessionId,omitempty"`
	Busy               bool                    `json:"busy,omitempty"`
	AgentName          string                  `json:"agentName,omitempty"`
	AgentVersion       string                  `json:"agentVersion,omitempty"`
	Previewing         bool                    `json:"previewing,omitempty"`
	ActiveSnapshot     string                  `json:"activeSnapshot,omitempty"`
	LastRecovery       string                  `json:"lastRecovery,omitempty"`
	PendingPermission  *PendingPermission      `json:"pendingPermission,omitempty"`
	PendingPermissions []PendingPermission     `json:"pendingPermissions,omitempty"`
	PromptText         string                  `json:"promptText,omitempty"`
	Update             *acp.SessionUpdate      `json:"update,omitempty"`
	RequestID          string                  `json:"requestId,omitempty"`
	ToolCall           *acp.PermissionToolCall `json:"toolCall,omitempty"`
	Options            []acp.PermissionOption  `json:"options,omitempty"`
	StopReason         string                  `json:"stopReason,omitempty"`
	Kind               string                  `json:"kind,omitempty"`
	Recovery           string                  `json:"recovery,omitempty"`
	StderrTail         string                  `json:"stderrTail,omitempty"`
	Error              string                  `json:"error,omitempty"`
}

type clientConn struct {
	conn      net.Conn
	out       chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

func newClientConn(conn net.Conn) *clientConn {
	cc := &clientConn{
		conn: conn,
		out:  make(chan []byte, clientOutQueueSize),
		done: make(chan struct{}),
	}
	go cc.writeLoop()
	return cc
}

func (c *clientConn) writeLoop() {
	defer c.close()
	for {
		select {
		case <-c.done:
			return
		case data := <-c.out:
			_ = c.conn.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
			if _, err := c.conn.Write(data); err != nil {
				return
			}
		}
	}
}

func (c *clientConn) enqueueBytes(data []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.out <- data:
		return true
	case <-c.done:
		return false
	default:
		// Slow/stalled client: close it instead of blocking broadcast or ACP reads.
		c.close()
		return false
	}
}

func (c *clientConn) send(ev Event) {
	data, err := marshalEvent(ev)
	if err != nil {
		return
	}
	c.enqueueBytes(data)
}

func (c *clientConn) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

func marshalEvent(ev Event) ([]byte, error) {
	data, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

type permWaiter struct {
	seq  int64
	info PendingPermission
	ch   chan acp.PermissionResponse
}

// Server hosts persistent ACP sessions over a local Unix domain socket.
type Server struct {
	cfg Config

	clientsMu sync.Mutex
	clients   map[*clientConn]struct{}

	stateMu        sync.Mutex
	closed         bool
	sessionGen     uint64
	activePromptID uint64
	promptSeq      atomic.Uint64
	agent          *acp.Client
	agentInfo      acp.AgentInfo
	sessionID      string
	busy           bool
	promptCancel   context.CancelFunc
	pendingPerms   map[string]*permWaiter
	permSeq        atomic.Int64

	wg sync.WaitGroup
}

// NewServer constructs a daemon Server.
func NewServer(cfg Config) *Server {
	return &Server{
		cfg:          cfg,
		clients:      make(map[*clientConn]struct{}),
		pendingPerms: make(map[string]*permWaiter),
	}
}

// Serve listens on cfg.SocketPath until ctx is cancelled, then cleans up cleanly.
func (s *Server) Serve(ctx context.Context) error {
	if s.cfg.SocketPath == "" {
		return errors.New("daemon socket path is required")
	}
	if err := ensurePrivateSocketDir(filepath.Dir(s.cfg.SocketPath)); err != nil {
		return err
	}
	if err := cleanStaleSocket(s.cfg.SocketPath); err != nil {
		return err
	}

	ln, err := net.Listen("unix", s.cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.SocketPath, err)
	}
	if err := os.Chmod(s.cfg.SocketPath, 0o600); err != nil {
		_ = ln.Close()
		return fmt.Errorf("chmod socket %s: %w", s.cfg.SocketPath, err)
	}

	defer func() {
		s.stateMu.Lock()
		s.closed = true
		s.stateMu.Unlock()
		_ = ln.Close()
		s.closeAllClients()
		s.resetSession()
		s.wg.Wait()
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
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handleConn(ctx, conn)
		}()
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
	cc := newClientConn(conn)
	// Enqueue initial state snapshot before registering for live broadcasts so
	// clients always observe initial state first.
	cc.send(s.snapshotState())
	s.addClient(cc)
	defer func() {
		s.removeClient(cc)
		cc.close()
	}()

	reader := bufio.NewReaderSize(conn, 64*1024)
	for {
		line, tooLong, err := readBoundedLine(reader, maxCommandLineBytes)
		if tooLong {
			cc.send(Event{Type: "error", Error: "command line exceeds maximum size"})
			return
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var cmd Command
			if uErr := json.Unmarshal(trimmed, &cmd); uErr != nil {
				cc.send(Event{Type: "error", Error: fmt.Sprintf("invalid command: %v", uErr)})
			} else {
				s.handleCommand(ctx, cc, cmd)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				cc.send(Event{Type: "error", Error: err.Error()})
			}
			return
		}
	}
}

func readBoundedLine(r *bufio.Reader, limit int) ([]byte, bool, error) {
	var buf bytes.Buffer
	for {
		frag, err := r.ReadSlice('\n')
		if buf.Len()+len(frag) > limit {
			return nil, true, nil
		}
		buf.Write(frag)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf.Bytes(), false, err
		}
	}
}

func (s *Server) handleCommand(ctx context.Context, cc *clientConn, cmd Command) {
	switch cmd.Type {
	case "status":
		cc.send(s.snapshotState())

	case "prompt":
		s.startPrompt(ctx, cc, cmd.Text, cmd.Images)

	case "cancel":
		s.cancelPrompt(ctx)

	case "permission":
		if err := s.resolvePermission(cmd.RequestID, cmd.OptionID, cmd.Cancelled); err != nil {
			cc.send(Event{Type: "error", Error: err.Error()})
		}

	case "reset":
		s.resetSession()
		s.broadcast(s.snapshotState())

	case "overlay":
		if err := s.handleOverlay(ctx, cmd.Action, cmd.Message); err != nil {
			cc.send(Event{Type: "error", Error: err.Error()})
			return
		}
		s.broadcast(s.snapshotState())

	default:
		cc.send(Event{Type: "error", Error: fmt.Sprintf("unknown command type %q", cmd.Type)})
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
			cc.send(Event{Type: "error", Error: fmt.Sprintf("attach image %s: %v", imgPath, err)})
			return
		}
		blocks = append(blocks, blk)
	}
	if len(blocks) == 0 {
		cc.send(Event{Type: "error", Error: "prompt text or image is required"})
		return
	}

	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		cc.send(Event{Type: "error", Error: "daemon is shutting down"})
		return
	}
	if s.busy {
		s.stateMu.Unlock()
		cc.send(Event{Type: "error", Error: "a prompt is already in progress"})
		return
	}
	promptCtx, cancel := context.WithCancel(ctx)
	myPromptID := s.promptSeq.Add(1)
	s.busy = true
	s.activePromptID = myPromptID
	s.promptCancel = cancel
	s.stateMu.Unlock()

	s.broadcast(s.snapshotState())

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()

		var (
			sessionID  string
			stopReason string
			promptErr  error
			client     *acp.Client
			gen        uint64
		)

		client, sessionID, gen, promptErr = s.ensureSession(promptCtx)
		if promptErr == nil {
			s.broadcast(s.snapshotState())
			s.broadcast(Event{
				Type:       "prompt_started",
				SessionID:  sessionID,
				PromptText: text,
			})

			res, err := client.Prompt(promptCtx, acp.PromptParams{
				SessionID: sessionID,
				Prompt:    blocks,
			})
			if err != nil {
				promptErr = err
			} else {
				stopReason = res.StopReason
			}
		}

		// Clear busy and dead-agent state BEFORE broadcasting prompt_done so a client
		// reacting to prompt_done with an immediate follow-up prompt never races.
		var deadClient *acp.Client
		s.stateMu.Lock()
		if client != nil && isClientClosed(client) && s.agent == client && s.sessionGen == gen {
			deadClient = s.agent
			s.agent = nil
			s.agentInfo = acp.AgentInfo{}
			s.sessionID = ""
		}
		if s.activePromptID == myPromptID {
			s.busy = false
			s.activePromptID = 0
			s.promptCancel = nil
			s.clearPendingPermissionsLocked(acp.CancelPermission())
		}
		s.stateMu.Unlock()

		if deadClient != nil {
			_ = deadClient.Close()
		}

		doneEv := Event{
			Type:       "prompt_done",
			SessionID:  sessionID,
			StopReason: stopReason,
		}
		if promptErr != nil {
			doneEv.Error = promptErr.Error()
		}
		s.broadcast(doneEv)
		s.broadcast(s.snapshotState())
	}()
}

func isClientClosed(c *acp.Client) bool {
	if c == nil {
		return true
	}
	select {
	case <-c.Done():
		return true
	default:
		return false
	}
}

func (s *Server) ensureSession(ctx context.Context) (*acp.Client, string, uint64, error) {
	var stale *acp.Client
	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return nil, "", 0, errors.New("daemon is shutting down")
	}
	if s.agent != nil {
		if !isClientClosed(s.agent) && s.sessionID != "" {
			agent, sid, gen := s.agent, s.sessionID, s.sessionGen
			s.stateMu.Unlock()
			return agent, sid, gen, nil
		}
		// Previous ACP subprocess died or never completed session setup; clean it up.
		stale = s.agent
		s.agent = nil
		s.agentInfo = acp.AgentInfo{}
		s.sessionID = ""
		s.sessionGen++
	}
	gen := s.sessionGen
	s.stateMu.Unlock()

	if stale != nil {
		_ = stale.Close()
	}

	factory := s.cfg.AgentFactory
	if factory == nil {
		factory = defaultAgentFactory(s.cfg.WorkDir)
	}

	onUpdate := func(u acp.SessionUpdate) {
		s.onAgentUpdate(gen, u)
	}
	onPerm := func(pCtx context.Context, req acp.PermissionRequest) (acp.PermissionResponse, error) {
		return s.onAgentPermission(gen, pCtx, req)
	}

	client, err := factory(ctx, onUpdate, onPerm)
	if err != nil {
		return nil, "", gen, err
	}

	initRes, err := client.Initialize(ctx)
	if err != nil {
		_ = client.Close()
		return nil, "", gen, fmt.Errorf("acp initialize: %w", err)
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
				return nil, "", gen, fmt.Errorf("acp authenticate (%s): %w", methodID, authErr)
			}
			sess, err = client.NewSession(ctx, acp.NewSessionParams{CWD: cwd})
		}
	}
	if err != nil {
		_ = client.Close()
		return nil, "", gen, fmt.Errorf("acp session/new: %w", err)
	}

	s.stateMu.Lock()
	if s.closed || s.sessionGen != gen || ctx.Err() != nil || s.agent != nil {
		s.stateMu.Unlock()
		_ = client.Close()
		if ctx.Err() != nil {
			return nil, "", gen, ctx.Err()
		}
		return nil, "", gen, errors.New("session reset during initialization")
	}
	s.agent = client
	s.agentInfo = initRes.AgentInfo
	s.sessionID = sess.SessionID
	s.stateMu.Unlock()

	return client, sess.SessionID, gen, nil
}

func (s *Server) cancelPrompt(ctx context.Context) {
	s.stateMu.Lock()
	agent := s.agent
	sid := s.sessionID
	cancel := s.promptCancel
	promptID := s.activePromptID
	s.clearPendingPermissionsLocked(acp.CancelPermission())
	s.stateMu.Unlock()

	if agent != nil && sid != "" {
		_ = agent.Cancel(ctx, sid)
		if cancel != nil {
			// Give the agent a grace period to return stopReason: "cancelled" cleanly
			// before forcefully cancelling the local prompt context.
			go func() {
				timer := time.NewTimer(cancelGraceTimeout)
				defer timer.Stop()
				<-timer.C
				s.stateMu.Lock()
				stillSame := s.activePromptID == promptID && s.busy
				s.stateMu.Unlock()
				if stillSame {
					cancel()
				}
			}()
		}
		return
	}
	if cancel != nil {
		cancel()
	}
}

func (s *Server) resetSession() {
	s.stateMu.Lock()
	agent := s.agent
	cancel := s.promptCancel
	s.sessionGen++
	s.agent = nil
	s.agentInfo = acp.AgentInfo{}
	s.sessionID = ""
	s.busy = false
	s.activePromptID = 0
	s.promptCancel = nil
	s.clearPendingPermissionsLocked(acp.CancelPermission())
	s.stateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if agent != nil {
		_ = agent.Close()
	}
}

func (s *Server) onAgentUpdate(gen uint64, u acp.SessionUpdate) {
	s.stateMu.Lock()
	stale := s.sessionGen != gen || s.closed
	s.stateMu.Unlock()
	if stale {
		return
	}
	s.broadcast(Event{
		Type:      "update",
		SessionID: u.SessionID,
		Update:    &u,
	})
}

func (s *Server) onAgentPermission(gen uint64, ctx context.Context, req acp.PermissionRequest) (acp.PermissionResponse, error) {
	seq := s.permSeq.Add(1)
	reqID := fmt.Sprintf("perm-%d", seq)
	ch := make(chan acp.PermissionResponse, 1)
	info := PendingPermission{
		RequestID: reqID,
		SessionID: req.SessionID,
		ToolCall:  req.ToolCall,
		Options:   req.Options,
	}

	s.stateMu.Lock()
	if s.sessionGen != gen || s.closed {
		s.stateMu.Unlock()
		return acp.CancelPermission(), nil
	}
	s.pendingPerms[reqID] = &permWaiter{seq: seq, info: info, ch: ch}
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
		delete(s.pendingPerms, reqID)
		s.stateMu.Unlock()
		s.broadcast(s.snapshotState())
		return acp.CancelPermission(), nil
	}
}

func (s *Server) resolvePermission(requestID, optionID string, cancelled bool) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if len(s.pendingPerms) == 0 {
		return errors.New("no pending permission request")
	}

	var waiter *permWaiter
	if requestID != "" {
		waiter = s.pendingPerms[requestID]
		if waiter == nil {
			return fmt.Errorf("permission request %q is not active", requestID)
		}
	} else {
		// Pick oldest pending permission if requestId was omitted.
		for _, w := range s.pendingPerms {
			if waiter == nil || w.seq < waiter.seq {
				waiter = w
			}
		}
	}

	if !cancelled {
		if optionID == "" {
			return errors.New("optionId is required unless cancelled is true")
		}
		if len(waiter.info.Options) > 0 {
			valid := false
			for _, opt := range waiter.info.Options {
				if opt.OptionID == optionID {
					valid = true
					break
				}
			}
			if !valid {
				return fmt.Errorf("unknown permission optionId %q", optionID)
			}
		}
	}

	resp := acp.CancelPermission()
	if !cancelled {
		resp = acp.SelectPermission(optionID)
	}
	delete(s.pendingPerms, waiter.info.RequestID)
	select {
	case waiter.ch <- resp:
	default:
	}
	return nil
}

func (s *Server) clearPendingPermissionsLocked(resp acp.PermissionResponse) {
	for id, w := range s.pendingPerms {
		select {
		case w.ch <- resp:
		default:
		}
		delete(s.pendingPerms, id)
	}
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
	if len(s.pendingPerms) > 0 {
		waiters := make([]*permWaiter, 0, len(s.pendingPerms))
		for _, w := range s.pendingPerms {
			waiters = append(waiters, w)
		}
		sort.Slice(waiters, func(i, j int) bool { return waiters[i].seq < waiters[j].seq })
		perms := make([]PendingPermission, 0, len(waiters))
		for _, w := range waiters {
			perms = append(perms, w.info)
		}
		ev.PendingPermissions = perms
		first := perms[0]
		ev.PendingPermission = &first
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
		cc.close()
	}
}

func (s *Server) broadcast(ev Event) {
	data, err := marshalEvent(ev)
	if err != nil {
		return
	}

	s.clientsMu.Lock()
	conns := make([]*clientConn, 0, len(s.clients))
	for cc := range s.clients {
		conns = append(conns, cc)
	}
	s.clientsMu.Unlock()

	for _, cc := range conns {
		cc.enqueueBytes(data)
	}
}

func defaultAgentFactory(workDir string) AgentFactory {
	return func(ctx context.Context, onUpdate acp.UpdateHandler, onPerm acp.PermissionHandler) (*acp.Client, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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

func ensurePrivateSocketDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat socket directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("socket directory %s is not a real directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("socket directory %s is not owned by current user", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("chmod socket directory %s: %w", dir, err)
		}
	}
	return nil
}

func cleanStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat socket %s: %w", path, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("path %s exists and is not a Unix socket", path)
	}
	conn, err := net.DialTimeout("unix", path, staleSocketProbeWait)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("daemon already running on %s", path)
	}
	return os.Remove(path)
}
