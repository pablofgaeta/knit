package watchdog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const (
	defaultCrashThreshold  = 3
	defaultCrashWindow     = 10 * time.Second
	defaultRestartBackoff  = 500 * time.Millisecond
	defaultMaxBackoff      = 5 * time.Second
	defaultShutdownTimeout = 3 * time.Second
	defaultChildWaitDelay  = 1 * time.Second
	stderrTailLimit        = 4096
)

// ErrCrashLoop indicates the shell hit an unrecoverable crash loop (used for systemd exit status).
var ErrCrashLoop = errors.New("unrecoverable crash loop")

// Process represents a running supervised child process.
type Process interface {
	Wait() error
	Terminate() error
	Kill() error
}

// LaunchConfig configures a supervised shell invocation.
type LaunchConfig struct {
	ShellDir   string
	RuntimeDir string
	Stdout     io.Writer
	Stderr     io.Writer
}

// Launcher starts a child process.
type Launcher interface {
	Start(ctx context.Context, cfg LaunchConfig) (Process, error)
}

// EventKind classifies supervisor lifecycle transitions.
type EventKind string

const (
	EventStarted       EventKind = "started"
	EventExited        EventKind = "exited"
	EventCrashLoop     EventKind = "crash_loop"
	EventRecovered     EventKind = "recovered"
	EventRecoveryError EventKind = "recovery_error"
)

// Event describes a supervisor lifecycle transition for logging or daemon subscribers.
type Event struct {
	Kind       EventKind
	Timestamp  time.Time
	Err        error
	StderrTail string
	Recovery   string
}

// Supervisor runs Quickshell, detects crash loops, and invokes automatic recovery.
type Supervisor struct {
	Launcher        Launcher
	ShellDir        string
	RuntimeDir      string
	CrashThreshold  int
	CrashWindow     time.Duration
	RestartBackoff  time.Duration
	MaxBackoff      time.Duration
	ShutdownTimeout time.Duration
	Stdout          io.Writer
	Stderr          io.Writer
	Now             func() time.Time
	Sleep           func(context.Context, time.Duration) error
	Recover         func(ctx context.Context, stderrTail string) (string, error)
	OnEvent         func(Event)
}

// Run supervises the child process until it exits cleanly, ctx is cancelled, or an unrecoverable crash loop occurs.
func (s *Supervisor) Run(ctx context.Context) error {
	launcher := s.Launcher
	if launcher == nil {
		launcher = OSLauncher{}
	}
	threshold := s.CrashThreshold
	if threshold <= 0 {
		threshold = defaultCrashThreshold
	}
	window := s.CrashWindow
	if window <= 0 {
		window = defaultCrashWindow
	}
	baseBackoff := s.RestartBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultRestartBackoff
	}
	maxBackoff := s.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultMaxBackoff
	}
	if maxBackoff < baseBackoff {
		maxBackoff = baseBackoff
	}
	shutdownTimeout := s.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = defaultShutdownTimeout
	}

	backoff := baseBackoff
	var crashes []time.Time

	for {
		if ctx.Err() != nil {
			return nil
		}

		tail := newTailBuffer(stderrTailLimit)
		stderr := io.Writer(tail)
		if s.Stderr != nil {
			stderr = &teeTailWriter{tail: tail, forward: s.Stderr}
		}

		startedAt := s.now()
		proc, err := launcher.Start(ctx, LaunchConfig{
			ShellDir:   s.ShellDir,
			RuntimeDir: s.RuntimeDir,
			Stdout:     s.Stdout,
			Stderr:     stderr,
		})
		if err != nil {
			return fmt.Errorf("start shell: %w", err)
		}
		s.emit(Event{Kind: EventStarted, Timestamp: startedAt})

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- proc.Wait()
		}()

		select {
		case <-ctx.Done():
			_ = proc.Terminate()
			select {
			case <-waitCh:
			case <-time.After(shutdownTimeout):
				_ = proc.Kill()
				<-waitCh
			}
			return nil

		case err := <-waitCh:
			// Ignore signal-induced child exits during supervisor shutdown so we never
			// misclassify a session exit as a crash loop or trigger a false rollback.
			if ctx.Err() != nil {
				return nil
			}

			now := s.now()
			stderrTail := tail.String()
			s.emit(Event{
				Kind:       EventExited,
				Timestamp:  now,
				Err:        err,
				StderrTail: stderrTail,
			})

			if err == nil {
				return nil
			}

			crashes = pruneCrashes(crashes, now, window)
			if len(crashes) == 0 || now.Sub(startedAt) > window {
				backoff = baseBackoff
			}
			crashes = append(crashes, now)

			if len(crashes) >= threshold {
				s.emit(Event{
					Kind:       EventCrashLoop,
					Timestamp:  now,
					Err:        err,
					StderrTail: stderrTail,
				})
				crashes = nil

				if s.Recover == nil {
					return fmt.Errorf("%w (%d crashes within %s): %v", ErrCrashLoop, threshold, window, err)
				}

				desc, recErr := s.Recover(ctx, stderrTail)
				if recErr != nil {
					s.emit(Event{
						Kind:       EventRecoveryError,
						Timestamp:  s.now(),
						Err:        recErr,
						StderrTail: stderrTail,
					})
					return fmt.Errorf("%w: recovery failed: %w", ErrCrashLoop, recErr)
				}

				s.emit(Event{
					Kind:       EventRecovered,
					Timestamp:  s.now(),
					StderrTail: stderrTail,
					Recovery:   desc,
				})
				backoff = baseBackoff
				continue
			}

			if err := s.sleep(ctx, backoff); err != nil {
				return nil
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (s *Supervisor) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Supervisor) sleep(ctx context.Context, d time.Duration) error {
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *Supervisor) emit(ev Event) {
	if s.OnEvent != nil {
		s.OnEvent(ev)
	}
}

func pruneCrashes(crashes []time.Time, now time.Time, window time.Duration) []time.Time {
	kept := crashes[:0]
	for _, ts := range crashes {
		if now.Sub(ts) <= window {
			kept = append(kept, ts)
		}
	}
	return kept
}

// OSLauncher starts the host `qs` binary.
type OSLauncher struct{}

func (OSLauncher) Start(_ context.Context, cfg LaunchConfig) (Process, error) {
	var args []string
	if cfg.ShellDir != "" {
		args = []string{"-p", cfg.ShellDir}
	}
	cmd := exec.Command("qs", args...)
	env := os.Environ()
	if cfg.RuntimeDir != "" {
		env = append(env, "KNIT_RUNTIME_DIR="+cfg.RuntimeDir)
	}
	if os.Getenv("QT_QPA_PLATFORMTHEME") == "" {
		env = append(env, "QT_QPA_PLATFORMTHEME=xdgdesktopportal")
	}
	cmd.Env = env
	cmd.Stdout = cfg.Stdout
	cmd.Stderr = cfg.Stderr
	// WaitDelay ensures Wait() returns promptly even if a descendant app launched
	// from the desktop shell inherited stderr and outlives `qs`.
	cmd.WaitDelay = defaultChildWaitDelay
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &osProcess{cmd: cmd}, nil
}

type osProcess struct {
	cmd *exec.Cmd
}

func (p *osProcess) Wait() error {
	err := p.cmd.Wait()
	// A clean exit 0 whose stderr pipe was still held by a descendant app hits
	// exec.ErrWaitDelay; treat that as a clean exit rather than a crash.
	if errors.Is(err, exec.ErrWaitDelay) && p.cmd.ProcessState != nil && p.cmd.ProcessState.Success() {
		return nil
	}
	return err
}

func (p *osProcess) Terminate() error {
	if p.cmd.Process == nil {
		return nil
	}
	err := p.cmd.Process.Signal(syscall.SIGTERM)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func (p *osProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	err := p.cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

// teeTailWriter writes to tail first and ignores forward write errors so a broken
// journal/stderr sink never halts crash diagnostic capture.
type teeTailWriter struct {
	tail    *tailBuffer
	forward io.Writer
}

func (w *teeTailWriter) Write(p []byte) (int, error) {
	_, _ = w.tail.Write(p)
	if w.forward != nil {
		_, _ = w.forward.Write(p)
	}
	return len(p), nil
}

type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   bytes.Buffer
}

func newTailBuffer(limit int) *tailBuffer {
	return &tailBuffer{limit: limit}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(p) >= t.limit {
		t.buf.Reset()
		t.buf.Write(p[len(p)-t.limit:])
		return len(p), nil
	}

	overflow := t.buf.Len() + len(p) - t.limit
	if overflow > 0 {
		t.buf.Next(overflow)
	}
	t.buf.Write(p)
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.buf.Bytes()
	// Strip any leading UTF-8 continuation bytes left after ring truncation.
	for len(b) > 0 && b[0]&0xC0 == 0x80 {
		b = b[1:]
	}
	return string(bytes.TrimSpace(b))
}
