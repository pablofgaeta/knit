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
	"github.com/pablofgaeta/knit/runtime/internal/paths"
	"github.com/pablofgaeta/knit/runtime/internal/policy"
	"github.com/pablofgaeta/knit/runtime/internal/transcript"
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
	SocketPath             string
	WorkDir                string
	AuthMethod             string
	AgentCommand           []string
	SessionMode            string
	AgentModel             string
	AgentFactory           AgentFactory
	Policy                 *policy.Evaluator
	AutoPreview            bool
	DigestFn               func() (userstore.TreeDigest, error)
	ActiveDigestFn         func() (userstore.TreeDigest, error)
	LatestSnapshotDigestFn func() (userstore.TreeDigest, error)
	Overlay                OverlayController
	OnOverlayChanged       func(context.Context, userstore.OverlayChanges)
	Transcripts            *transcript.Store
}

// Command is an NDJSON request sent by a socket client (QML shell or `knit ask`).
type Command struct {
	Type      string   `json:"type"`
	Text      string   `json:"text,omitempty"`
	Images    []string `json:"images,omitempty"`
	RequestID string   `json:"requestId,omitempty"`
	OptionID  string   `json:"optionId,omitempty"`
	MethodID  string   `json:"methodId,omitempty"`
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

// PendingAuth describes an in-flight sign-in prompt awaiting user selection.
type PendingAuth struct {
	RequestID string           `json:"requestId"`
	AgentName string           `json:"agentName,omitempty"`
	Methods   []acp.AuthMethod `json:"methods"`
}

// Event is an NDJSON message broadcast by the daemon to connected clients.
type Event struct {
	Type               string                     `json:"type"`
	SessionID          string                     `json:"sessionId,omitempty"`
	Busy               bool                       `json:"busy,omitempty"`
	AgentName          string                     `json:"agentName,omitempty"`
	AgentVersion       string                     `json:"agentVersion,omitempty"`
	Previewing         bool                       `json:"previewing,omitempty"`
	ActiveSnapshot     string                     `json:"activeSnapshot,omitempty"`
	LastRecovery       string                     `json:"lastRecovery,omitempty"`
	PendingPermission  *PendingPermission         `json:"pendingPermission,omitempty"`
	PendingPermissions []PendingPermission        `json:"pendingPermissions,omitempty"`
	PendingAuth        *PendingAuth               `json:"pendingAuth,omitempty"`
	PromptText         string                     `json:"promptText,omitempty"`
	Update             *acp.SessionUpdate         `json:"update,omitempty"`
	RequestID          string                     `json:"requestId,omitempty"`
	ToolCall           *acp.PermissionToolCall    `json:"toolCall,omitempty"`
	Options            []acp.PermissionOption     `json:"options,omitempty"`
	StopReason         string                     `json:"stopReason,omitempty"`
	Kind               string                     `json:"kind,omitempty"`
	Recovery           string                     `json:"recovery,omitempty"`
	StderrTail         string                     `json:"stderrTail,omitempty"`
	Authenticating     bool                       `json:"authenticating,omitempty"`
	AuthMethod         string                     `json:"authMethod,omitempty"`
	AuthName           string                     `json:"authName,omitempty"`
	AuthMethods        []acp.AuthMethod           `json:"authMethods,omitempty"`
	Description        string                     `json:"description,omitempty"`
	Messages           []transcript.ReplayMessage `json:"messages,omitempty"`
	Error              string                     `json:"error,omitempty"`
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

type authSelection struct {
	methodID  string
	cancelled bool
}

type authWaiter struct {
	info PendingAuth
	ch   chan authSelection
}

// Server hosts persistent ACP sessions over a local Unix domain socket.
type Server struct {
	cfg Config

	clientsMu     sync.Mutex
	clientsClosed bool
	clients       map[*clientConn]struct{}

	// Lock ordering: broadcastMu -> stateMu -> clientsMu, and broadcastMu -> Transcripts.mu.
	// Never call recordTranscript or persistAttachments while holding stateMu.
	broadcastMu sync.Mutex

	stateMu         sync.Mutex
	closed          bool
	sessionGen      uint64
	activePromptID  uint64
	promptSeq       atomic.Uint64
	agent           *acp.Client
	agentInfo       acp.AgentInfo
	sessionID       string
	authenticating  bool
	authMethod      string
	authName        string
	busy            bool
	promptCancelled bool
	promptCancel    context.CancelFunc
	pendingPerms    map[string]*permWaiter
	permSeq         atomic.Int64
	pendingAuth     *authWaiter
	authSeq         atomic.Int64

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
	if err := paths.EnsurePrivateDir(filepath.Dir(s.cfg.SocketPath)); err != nil {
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
	s.broadcastMu.Lock()
	s.stateMu.Lock()
	sid := s.sessionID
	s.stateMu.Unlock()
	if sid != "" {
		s.recordTranscript(transcript.Entry{
			Type:      "watchdog",
			SessionID: sid,
			Kind:      kind,
			Recovery:  recovery,
		})
	}
	s.broadcast(Event{
		Type:       "watchdog",
		Kind:       kind,
		Recovery:   recovery,
		StderrTail: stderrTail,
	})
	s.broadcast(s.snapshotState())
	s.broadcastMu.Unlock()
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	cc := newClientConn(conn)
	// Enqueue initial state snapshot (plus active-session history replay) and register
	// client under broadcastMu so no concurrent update or state broadcast can race or duplicate.
	s.broadcastMu.Lock()
	st := s.snapshotState()
	cc.send(st)
	if s.cfg.Transcripts != nil && st.SessionID != "" {
		if msgs, err := s.cfg.Transcripts.ReplayTurns(st.SessionID, transcript.DefaultMaxReplayTurns); err == nil && len(msgs) > 0 {
			cc.send(Event{
				Type:      "history",
				SessionID: st.SessionID,
				Messages:  msgs,
			})
		}
	}
	added := s.addClient(cc)
	s.broadcastMu.Unlock()
	if !added {
		cc.close()
		return
	}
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
		s.broadcastMu.Lock()
		cc.send(s.snapshotState())
		s.broadcastMu.Unlock()

	case "prompt":
		s.startPrompt(ctx, cc, cmd.Text, cmd.Images)

	case "cancel":
		s.cancelPrompt(ctx)

	case "permission":
		if err := s.resolvePermission(cmd.RequestID, cmd.OptionID, cmd.Cancelled); err != nil {
			cc.send(Event{Type: "error", Error: err.Error()})
		}

	case "auth":
		if err := s.resolveAuth(cmd.RequestID, cmd.MethodID, cmd.Cancelled); err != nil {
			cc.send(Event{Type: "error", Error: err.Error()})
		}

	case "reset":
		s.resetSession()
		s.broadcastState()

	case "overlay":
		if err := s.handleOverlay(ctx, cmd.Action, cmd.Message); err != nil {
			cc.send(Event{Type: "error", Error: err.Error()})
			return
		}
		s.broadcastState()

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
	s.promptCancelled = false
	s.activePromptID = myPromptID
	s.promptCancel = cancel
	s.stateMu.Unlock()

	s.broadcastState()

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
			persistedImages := s.persistAttachments(sessionID, images)
			s.broadcastMu.Lock()
			s.stateMu.Lock()
			stillActive := s.activePromptID == myPromptID && s.sessionGen == gen && !s.closed
			s.stateMu.Unlock()
			if !stillActive {
				s.broadcastMu.Unlock()
				return
			}
			s.recordTranscript(transcript.Entry{
				Type:       "prompt_started",
				SessionID:  sessionID,
				PromptText: text,
				Images:     persistedImages,
			})
			s.broadcast(s.snapshotState())
			s.broadcast(Event{
				Type:       "prompt_started",
				SessionID:  sessionID,
				PromptText: text,
			})
			s.broadcastMu.Unlock()

			var (
				beforeDigest userstore.TreeDigest
				beforeOK     bool
			)
			if s.cfg.AutoPreview && s.cfg.DigestFn != nil && s.cfg.Overlay != nil {
				if d, dErr := s.cfg.DigestFn(); dErr == nil {
					beforeDigest = d
					beforeOK = true
				}
			}

			res, err := client.Prompt(promptCtx, acp.PromptParams{
				SessionID: sessionID,
				Prompt:    blocks,
			})
			if err != nil && isAuthRequiredErr(err) && promptCtx.Err() == nil {
				var oldClient *acp.Client
				s.stateMu.Lock()
				canRetry := s.activePromptID == myPromptID && s.sessionGen == gen && !s.closed && !s.promptCancelled && s.agent == client
				if canRetry {
					oldClient = s.agent
					s.agent = nil
					s.agentInfo = acp.AgentInfo{}
					s.sessionID = ""
					s.sessionGen++
				}
				s.stateMu.Unlock()
				if oldClient != nil {
					_ = oldClient.Close()
				}
				if canRetry {
					client2, sid2, gen2, err2 := s.ensureSession(promptCtx)
					if err2 != nil {
						err = err2
					} else {
						client, sessionID, gen = client2, sid2, gen2
						retryImages := s.persistAttachments(sessionID, persistedImages)
						s.broadcastMu.Lock()
						s.stateMu.Lock()
						cancelled := s.promptCancelled
						stillOK := s.activePromptID == myPromptID && s.sessionGen == gen && !s.closed && !cancelled
						s.stateMu.Unlock()
						if stillOK {
							s.recordTranscript(transcript.Entry{
								Type:       "prompt_started",
								SessionID:  sessionID,
								PromptText: text,
								Images:     retryImages,
							})
							s.broadcast(s.snapshotState())
						}
						s.broadcastMu.Unlock()
						if stillOK {
							res, err = client.Prompt(promptCtx, acp.PromptParams{
								SessionID: sessionID,
								Prompt:    blocks,
							})
						} else if cancelled {
							err = context.Canceled
						}
					}
				}
			}
			if err != nil {
				promptErr = err
			} else {
				stopReason = res.StopReason
				if beforeOK && stopReason != "cancelled" && promptCtx.Err() == nil {
					s.stateMu.Lock()
					stillCurrent := s.activePromptID == myPromptID && s.sessionGen == gen && !s.closed && !s.promptCancelled
					s.stateMu.Unlock()
					if stillCurrent {
						if afterDigest, dErr := s.cfg.DigestFn(); dErr == nil {
							if diff := userstore.DiffDigests(beforeDigest, afterDigest); diff.Any() {
								previewOK := false
								reloaded := false
								previewErrMsg := ""
								if st, stErr := s.cfg.Overlay.Status(); stErr == nil {
									if st.Previewing {
										previewOK = true
									} else if _, pErr := s.cfg.Overlay.Preview(promptCtx); pErr == nil {
										previewOK = true
									} else {
										previewErrMsg = pErr.Error()
									}
								} else {
									previewErrMsg = stErr.Error()
								}
								if previewOK && s.cfg.OnOverlayChanged != nil {
									s.cfg.OnOverlayChanged(promptCtx, diff)
									reloaded = true
								}
								s.recordTranscript(transcript.Entry{
									Type:       "auto_preview",
									SessionID:  sessionID,
									PreviewOK:  &previewOK,
									Reloaded:   &reloaded,
									Categories: overlayCategories(diff),
									Error:      previewErrMsg,
								})
							}
						}
					}
				}
			}
		}

		// Hold broadcastMu across completion state transition + prompt_done + final state
		// so no concurrent broadcastState() can interleave a stale Busy:true after prompt_done.
		var (
			deadClient *acp.Client
			isCurrent  bool
		)
		s.broadcastMu.Lock()
		s.stateMu.Lock()
		if client != nil && isClientClosed(client) && s.agent == client && s.sessionGen == gen {
			deadClient = s.agent
			s.sessionGen++
			s.agent = nil
			s.agentInfo = acp.AgentInfo{}
			s.sessionID = ""
		}
		if s.activePromptID == myPromptID {
			isCurrent = true
			s.busy = false
			s.promptCancelled = false
			s.activePromptID = 0
			s.promptCancel = nil
			s.clearPendingPermissionsLocked(acp.CancelPermission())
			s.clearPendingAuthLocked()
		}
		s.stateMu.Unlock()

		if isCurrent {
			doneEv := Event{
				Type:       "prompt_done",
				SessionID:  sessionID,
				StopReason: stopReason,
			}
			if promptErr != nil {
				doneEv.Error = promptErr.Error()
			}
			if sessionID != "" {
				s.recordTranscript(transcript.Entry{
					Type:       "prompt_done",
					SessionID:  sessionID,
					StopReason: stopReason,
					Error:      doneEv.Error,
				})
			}
			s.broadcast(doneEv)
			s.broadcast(s.snapshotState())
		}
		s.broadcastMu.Unlock()

		if deadClient != nil {
			_ = deadClient.Close()
		}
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

func isAuthRequiredErr(err error) bool {
	var rpcErr *acp.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == acp.ErrAuthRequiredCode
}

func pickAuthMethod(methods []acp.AuthMethod, preferred string) acp.AuthMethod {
	want := strings.TrimSpace(preferred)
	if want != "" {
		for _, m := range methods {
			if m.ID == want {
				return m
			}
		}
		for _, m := range methods {
			if strings.EqualFold(strings.TrimSpace(m.ID), want) {
				return m
			}
		}
		return acp.AuthMethod{ID: want, Name: want}
	}
	if len(methods) > 0 {
		return methods[0]
	}
	return acp.AuthMethod{}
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
		factory = defaultAgentFactory(s.cfg.WorkDir, s.cfg.AgentCommand)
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
		if isAuthRequiredErr(err) && len(initRes.AuthMethods) > 0 {
			method, cancelled, reqErr := s.requestAuthMethod(ctx, gen, initRes.AgentInfo.Name, initRes.AuthMethods)
			if reqErr != nil {
				_ = client.Close()
				return nil, "", gen, reqErr
			}
			if cancelled {
				_ = client.Close()
				return nil, "", gen, errors.New("sign-in cancelled")
			}
			s.broadcastMu.Lock()
			s.stateMu.Lock()
			stillCurrent := !s.closed && s.sessionGen == gen
			if stillCurrent {
				s.authenticating = true
				s.authMethod = method.ID
				s.authName = method.Name
			}
			s.stateMu.Unlock()
			if stillCurrent {
				s.broadcast(Event{
					Type:        "auth_status",
					Kind:        "authenticating",
					AuthMethod:  method.ID,
					AuthName:    method.Name,
					Description: method.Description,
				})
			}
			s.broadcastMu.Unlock()

			authErr := client.Authenticate(ctx, method.ID)

			s.broadcastMu.Lock()
			s.stateMu.Lock()
			stillCurrent = !s.closed && s.sessionGen == gen
			if stillCurrent {
				s.authenticating = false
				s.authMethod = ""
				s.authName = ""
			}
			s.stateMu.Unlock()
			if stillCurrent {
				if authErr != nil {
					s.broadcast(Event{
						Type:       "auth_status",
						Kind:       "failed",
						AuthMethod: method.ID,
						AuthName:   method.Name,
						Error:      authErr.Error(),
					})
				} else {
					s.broadcast(Event{
						Type:       "auth_status",
						Kind:       "done",
						AuthMethod: method.ID,
						AuthName:   method.Name,
					})
				}
			}
			s.broadcastMu.Unlock()

			if authErr != nil {
				_ = client.Close()
				return nil, "", gen, fmt.Errorf("acp authenticate (%s): %w", method.ID, authErr)
			}
			sess, err = client.NewSession(ctx, acp.NewSessionParams{CWD: cwd})
		}
	}
	if err != nil {
		_ = client.Close()
		return nil, "", gen, fmt.Errorf("acp session/new: %w", err)
	}

	if s.cfg.SessionMode != "" {
		if mErr := client.ApplyPreferredMode(ctx, sess, s.cfg.SessionMode); mErr != nil {
			if ctx.Err() != nil {
				_ = client.Close()
				return nil, "", gen, ctx.Err()
			}
			if isClientClosed(client) {
				_ = client.Close()
				return nil, "", gen, fmt.Errorf("acp session/set_mode (%s): %w", s.cfg.SessionMode, mErr)
			}
			fmt.Fprintf(os.Stderr, "knit: acp session/set_mode (%s): %v\n", s.cfg.SessionMode, mErr)
		}
	}
	if s.cfg.AgentModel != "" {
		if mErr := client.ApplyPreferredModel(ctx, sess, s.cfg.AgentModel); mErr != nil {
			if ctx.Err() != nil {
				_ = client.Close()
				return nil, "", gen, ctx.Err()
			}
			if isClientClosed(client) {
				_ = client.Close()
				return nil, "", gen, fmt.Errorf("acp session/set_model (%s): %w", s.cfg.AgentModel, mErr)
			}
			fmt.Fprintf(os.Stderr, "knit: acp session/set_model (%s): %v\n", s.cfg.AgentModel, mErr)
		}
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
	if s.busy {
		s.promptCancelled = true
	}
	s.clearPendingPermissionsLocked(acp.CancelPermission())
	s.clearPendingAuthLocked()
	s.stateMu.Unlock()

	if agent != nil && sid != "" {
		_ = agent.Cancel(ctx, sid)
		if cancel != nil {
			// Give the agent a grace period to return stopReason: "cancelled" cleanly
			// before forcefully cancelling the local prompt context.
			go func() {
				timer := time.NewTimer(cancelGraceTimeout)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					cancel()
				case <-timer.C:
					s.stateMu.Lock()
					stillSame := s.activePromptID == promptID && s.busy
					s.stateMu.Unlock()
					if stillSame {
						cancel()
					}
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
	s.authenticating = false
	s.authMethod = ""
	s.authName = ""
	s.busy = false
	s.promptCancelled = false
	s.activePromptID = 0
	s.promptCancel = nil
	s.clearPendingPermissionsLocked(acp.CancelPermission())
	s.clearPendingAuthLocked()
	s.stateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if agent != nil {
		_ = agent.Close()
	}
}

func (s *Server) onAgentUpdate(gen uint64, u acp.SessionUpdate) {
	s.broadcastMu.Lock()
	s.stateMu.Lock()
	stale := s.sessionGen != gen || s.closed
	sid := u.SessionID
	if sid == "" {
		sid = s.sessionID
	}
	s.stateMu.Unlock()
	if stale {
		s.broadcastMu.Unlock()
		return
	}
	if sid != "" {
		s.recordTranscript(transcript.Entry{
			Type:      "update",
			SessionID: sid,
			Update:    transcript.SanitizeUpdate(u),
		})
	}
	s.broadcast(Event{
		Type:      "update",
		SessionID: sid,
		Update:    &u,
	})
	s.broadcastMu.Unlock()
}

func (s *Server) onAgentPermission(gen uint64, ctx context.Context, req acp.PermissionRequest) (acp.PermissionResponse, error) {
	s.stateMu.Lock()
	stale := s.sessionGen != gen || s.closed
	sid := req.SessionID
	if sid == "" {
		sid = s.sessionID
	}
	s.stateMu.Unlock()
	if stale {
		return acp.CancelPermission(), nil
	}

	if s.cfg.Policy != nil {
		dec := s.cfg.Policy.Evaluate(req)
		allowed := dec.Allow
		s.recordTranscript(transcript.Entry{
			Type:      "policy_decision",
			SessionID: sid,
			ToolKind:  req.ToolCall.Kind,
			ToolTitle: req.ToolCall.Title,
			Locations: req.ToolCall.Locations,
			Allowed:   &allowed,
			OptionID:  dec.OptionID,
			Reason:    dec.Reason,
		})
		if dec.Allow {
			return acp.SelectPermission(dec.OptionID), nil
		}
	} else {
		allowed := false
		s.recordTranscript(transcript.Entry{
			Type:      "policy_decision",
			SessionID: sid,
			ToolKind:  req.ToolCall.Kind,
			ToolTitle: req.ToolCall.Title,
			Locations: req.ToolCall.Locations,
			Allowed:   &allowed,
			Reason:    "no policy evaluator configured",
		})
	}

	seq := s.permSeq.Add(1)
	reqID := fmt.Sprintf("perm-%d", seq)
	ch := make(chan acp.PermissionResponse, 1)
	info := PendingPermission{
		RequestID: reqID,
		SessionID: req.SessionID,
		ToolCall:  req.ToolCall,
		Options:   req.Options,
	}

	s.broadcastMu.Lock()
	s.stateMu.Lock()
	if s.sessionGen != gen || s.closed {
		s.stateMu.Unlock()
		s.broadcastMu.Unlock()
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
	s.broadcastMu.Unlock()

	select {
	case resp := <-ch:
		s.recordTranscript(transcript.Entry{
			Type:      "permission_resolved",
			SessionID: sid,
			RequestID: reqID,
			ToolTitle: req.ToolCall.Title,
			OptionID:  resp.Outcome.OptionID,
			Cancelled: resp.Outcome.Outcome != "selected",
		})
		s.broadcastState()
		return resp, nil
	case <-ctx.Done():
		s.stateMu.Lock()
		delete(s.pendingPerms, reqID)
		s.stateMu.Unlock()
		s.recordTranscript(transcript.Entry{
			Type:      "permission_resolved",
			SessionID: sid,
			RequestID: reqID,
			ToolTitle: req.ToolCall.Title,
			Cancelled: true,
		})
		s.broadcastState()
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

func (s *Server) clearPendingAuthLocked() {
	if s.pendingAuth != nil {
		select {
		case s.pendingAuth.ch <- authSelection{cancelled: true}:
		default:
		}
		s.pendingAuth = nil
	}
}

func (s *Server) requestAuthMethod(ctx context.Context, gen uint64, agentName string, methods []acp.AuthMethod) (acp.AuthMethod, bool, error) {
	if strings.TrimSpace(s.cfg.AuthMethod) != "" {
		return pickAuthMethod(methods, s.cfg.AuthMethod), false, nil
	}
	methodsCopy := make([]acp.AuthMethod, len(methods))
	copy(methodsCopy, methods)

	reqID := fmt.Sprintf("auth-%d", s.authSeq.Add(1))
	ch := make(chan authSelection, 1)
	waiter := &authWaiter{
		info: PendingAuth{
			RequestID: reqID,
			AgentName: agentName,
			Methods:   methodsCopy,
		},
		ch: ch,
	}

	s.broadcastMu.Lock()
	s.stateMu.Lock()
	if s.closed || s.sessionGen != gen || s.promptCancelled {
		s.stateMu.Unlock()
		s.broadcastMu.Unlock()
		if ctx.Err() != nil {
			return acp.AuthMethod{}, true, ctx.Err()
		}
		return acp.AuthMethod{}, true, nil
	}
	s.pendingAuth = waiter
	s.stateMu.Unlock()

	s.broadcast(Event{
		Type:        "auth_request",
		RequestID:   reqID,
		AgentName:   agentName,
		AuthMethods: methodsCopy,
	})
	s.broadcast(s.snapshotState())
	s.broadcastMu.Unlock()

	select {
	case sel := <-ch:
		s.broadcastState()
		if sel.cancelled || strings.TrimSpace(sel.methodID) == "" {
			return acp.AuthMethod{}, true, nil
		}
		return pickAuthMethod(methods, sel.methodID), false, nil
	case <-ctx.Done():
		s.stateMu.Lock()
		if s.pendingAuth == waiter {
			s.pendingAuth = nil
		}
		s.stateMu.Unlock()
		s.broadcastState()
		return acp.AuthMethod{}, true, ctx.Err()
	}
}

func (s *Server) resolveAuth(requestID, methodID string, cancelled bool) error {
	s.stateMu.Lock()
	if s.pendingAuth == nil {
		s.stateMu.Unlock()
		return errors.New("no pending sign-in request")
	}
	if requestID != "" && s.pendingAuth.info.RequestID != requestID {
		s.stateMu.Unlock()
		return fmt.Errorf("sign-in request %q not found", requestID)
	}
	waiter := s.pendingAuth
	s.pendingAuth = nil
	s.stateMu.Unlock()

	select {
	case waiter.ch <- authSelection{methodID: strings.TrimSpace(methodID), cancelled: cancelled}:
	default:
	}
	s.broadcastState()
	return nil
}

func (s *Server) handleOverlay(ctx context.Context, action, message string) error {
	if s.cfg.Overlay == nil {
		return errors.New("overlay controller not configured")
	}
	var (
		before        userstore.TreeDigest
		beforeErr     error
		wasPreviewing bool
		statusOK      bool
	)
	if s.cfg.ActiveDigestFn != nil {
		before, beforeErr = s.cfg.ActiveDigestFn()
	}
	if st, stErr := s.cfg.Overlay.Status(); stErr == nil {
		wasPreviewing = st.Previewing
		statusOK = true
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
		if s.cfg.ActiveDigestFn != nil && beforeErr == nil && (action != "preview" || statusOK) {
			if after, afterErr := s.cfg.ActiveDigestFn(); afterErr == nil {
				base := before
				canDiff := true
				if action == "preview" && wasPreviewing {
					if s.cfg.LatestSnapshotDigestFn == nil {
						canDiff = false
					} else if snap, sErr := s.cfg.LatestSnapshotDigestFn(); sErr == nil {
						base = snap
					} else {
						canDiff = false
					}
				}
				if canDiff {
					if diff := userstore.DiffDigests(base, after); diff.Any() {
						s.cfg.OnOverlayChanged(ctx, diff)
					}
					return nil
				}
			}
		}
		s.cfg.OnOverlayChanged(ctx, userstore.FullReloadChanges())
	}
	return nil
}

func (s *Server) recordTranscript(entry transcript.Entry) {
	if s.cfg.Transcripts == nil || strings.TrimSpace(entry.SessionID) == "" {
		return
	}
	if err := s.cfg.Transcripts.Append(entry); err != nil {
		fmt.Fprintf(os.Stderr, "knit: transcript append error: %v\n", err)
	}
}

func (s *Server) persistAttachments(sessionID string, images []string) []string {
	if len(images) == 0 {
		return nil
	}
	if s.cfg.Transcripts == nil || strings.TrimSpace(sessionID) == "" {
		return append([]string(nil), images...)
	}
	persisted, err := s.cfg.Transcripts.PersistAttachments(sessionID, images)
	if err != nil {
		fmt.Fprintf(os.Stderr, "knit: transcript attachment error: %v\n", err)
	}
	return persisted
}

func overlayCategories(ch userstore.OverlayChanges) []string {
	var out []string
	if ch.Prefs {
		out = append(out, "prefs")
	}
	if ch.Widgets {
		out = append(out, "widgets")
	}
	if ch.Overrides {
		out = append(out, "overrides")
	}
	if ch.Compositor {
		out = append(out, "compositor")
	}
	if ch.Other {
		out = append(out, "other")
	}
	return out
}

func (s *Server) broadcastState() {
	s.broadcastMu.Lock()
	defer s.broadcastMu.Unlock()
	s.broadcast(s.snapshotState())
}

func (s *Server) snapshotState() Event {
	s.stateMu.Lock()
	ev := Event{
		Type:           "state",
		SessionID:      s.sessionID,
		Busy:           s.busy,
		AgentName:      s.agentInfo.Name,
		AgentVersion:   s.agentInfo.Version,
		Authenticating: s.authenticating,
		AuthMethod:     s.authMethod,
		AuthName:       s.authName,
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
	if s.pendingAuth != nil {
		methodsCopy := make([]acp.AuthMethod, len(s.pendingAuth.info.Methods))
		copy(methodsCopy, s.pendingAuth.info.Methods)
		pa := PendingAuth{
			RequestID: s.pendingAuth.info.RequestID,
			AgentName: s.pendingAuth.info.AgentName,
			Methods:   methodsCopy,
		}
		ev.PendingAuth = &pa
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

func (s *Server) addClient(cc *clientConn) bool {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	if s.clientsClosed {
		return false
	}
	s.clients[cc] = struct{}{}
	return true
}

func (s *Server) removeClient(cc *clientConn) {
	s.clientsMu.Lock()
	delete(s.clients, cc)
	s.clientsMu.Unlock()
}

func (s *Server) closeAllClients() {
	s.clientsMu.Lock()
	s.clientsClosed = true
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

func defaultAgentFactory(workDir string, command []string) AgentFactory {
	return func(ctx context.Context, onUpdate acp.UpdateHandler, onPerm acp.PermissionHandler) (*acp.Client, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cmd := command
		if len(cmd) == 0 {
			cmd = acp.DefaultCommand()
		}
		tr, err := acp.StartStdio(cmd, workDir, os.Stderr)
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
	if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ENOENT) {
		return fmt.Errorf("probe existing socket %s: %w", path, err)
	}
	return os.Remove(path)
}
