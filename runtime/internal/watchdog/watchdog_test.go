package watchdog

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type fakeStep struct {
	stderr       string
	err          error
	block        chan struct{}
	ignoreTerm   bool
	killUnblocks bool
}

type fakeProcess struct {
	step       fakeStep
	terminated bool
	killed     bool
	mu         sync.Mutex
}

func (p *fakeProcess) Wait() error {
	if p.step.block != nil {
		<-p.step.block
	}
	return p.step.err
}

func (p *fakeProcess) Terminate() error {
	p.mu.Lock()
	p.terminated = true
	p.mu.Unlock()
	if p.step.block != nil && !p.step.ignoreTerm {
		select {
		case <-p.step.block:
		default:
			close(p.step.block)
		}
	}
	return nil
}

func (p *fakeProcess) Kill() error {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	if p.step.block != nil {
		select {
		case <-p.step.block:
		default:
			close(p.step.block)
		}
	}
	return nil
}

type fakeLauncher struct {
	steps  []fakeStep
	starts int
	procs  []*fakeProcess
}

func (l *fakeLauncher) Start(_ context.Context, cfg LaunchConfig) (Process, error) {
	if l.starts >= len(l.steps) {
		return nil, errors.New("unexpected extra start")
	}
	step := l.steps[l.starts]
	l.starts++
	if step.stderr != "" && cfg.Stderr != nil {
		_, _ = cfg.Stderr.Write([]byte(step.stderr))
	}
	p := &fakeProcess{step: step}
	l.procs = append(l.procs, p)
	return p, nil
}

func noopSleep(context.Context, time.Duration) error { return nil }

func TestRunCleanExitStopsWithoutRestart(t *testing.T) {
	launcher := &fakeLauncher{
		steps: []fakeStep{{err: nil}},
	}
	sup := Supervisor{
		Launcher: launcher,
		Sleep:    noopSleep,
	}

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if launcher.starts != 1 {
		t.Fatalf("got %d starts, want 1", launcher.starts)
	}
}

func TestRunTransientCrashRestartsAndRecovers(t *testing.T) {
	crashErr := errors.New("exit status 1")
	launcher := &fakeLauncher{
		steps: []fakeStep{
			{err: crashErr, stderr: "transient warning"},
			{err: nil},
		},
	}

	recoverCalls := 0
	sup := Supervisor{
		Launcher:       launcher,
		CrashThreshold: 3,
		CrashWindow:    10 * time.Second,
		Sleep:          noopSleep,
		Recover: func(_ context.Context, _ string) (string, error) {
			recoverCalls++
			return "reverted", nil
		},
	}

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if launcher.starts != 2 {
		t.Fatalf("got %d starts, want 2", launcher.starts)
	}
	if recoverCalls != 0 {
		t.Fatalf("expected 0 recover calls, got %d", recoverCalls)
	}
}

func TestRunCrashLoopTriggersRecoveryAndRestartsWithStderrTail(t *testing.T) {
	crashErr := errors.New("exit status 1")
	launcher := &fakeLauncher{
		steps: []fakeStep{
			{err: crashErr, stderr: "qml error 1"},
			{err: crashErr, stderr: "qml error 2"},
			{err: crashErr, stderr: "Syntax error in broken.qml:12"},
			{err: nil},
		},
	}

	now := time.Unix(1000, 0)
	var capturedTail string
	recoverCalls := 0
	var events []EventKind

	sup := Supervisor{
		Launcher:       launcher,
		CrashThreshold: 3,
		CrashWindow:    10 * time.Second,
		Sleep:          noopSleep,
		Now: func() time.Time {
			now = now.Add(time.Second)
			return now
		},
		Recover: func(_ context.Context, tail string) (string, error) {
			recoverCalls++
			capturedTail = tail
			return "reverted-preview -> snap-1", nil
		},
		OnEvent: func(ev Event) {
			events = append(events, ev.Kind)
		},
	}

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if launcher.starts != 4 {
		t.Fatalf("got %d starts, want 4", launcher.starts)
	}
	if recoverCalls != 1 {
		t.Fatalf("got %d recover calls, want 1", recoverCalls)
	}
	if !strings.Contains(capturedTail, "Syntax error in broken.qml:12") {
		t.Fatalf("unexpected stderr tail: %q", capturedTail)
	}
	if len(events) == 0 {
		t.Fatal("expected lifecycle events to be emitted")
	}
}

func TestRunSpacedCrashesResetBackoffAndDoNotTriggerRecovery(t *testing.T) {
	crashErr := errors.New("exit status 1")
	launcher := &fakeLauncher{
		steps: []fakeStep{
			{err: crashErr},
			{err: crashErr},
			{err: crashErr},
			{err: nil},
		},
	}

	now := time.Unix(1000, 0)
	recoverCalls := 0
	var sleeps []time.Duration
	sup := Supervisor{
		Launcher:       launcher,
		CrashThreshold: 3,
		CrashWindow:    10 * time.Second,
		RestartBackoff: 500 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		Now: func() time.Time {
			now = now.Add(15 * time.Second)
			return now
		},
		Recover: func(_ context.Context, _ string) (string, error) {
			recoverCalls++
			return "should-not-run", nil
		},
	}

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if recoverCalls != 0 {
		t.Fatalf("expected 0 recover calls for spaced crashes, got %d", recoverCalls)
	}
	for i, d := range sleeps {
		if d != 500*time.Millisecond {
			t.Fatalf("sleep[%d] = %s, want reset base backoff 500ms", i, d)
		}
	}
}

func TestRunUnrecoverableCrashLoopWrapsErrCrashLoop(t *testing.T) {
	crashErr := errors.New("exit status 1")
	recErr := errors.New("nothing to recover")
	launcher := &fakeLauncher{
		steps: []fakeStep{
			{err: crashErr},
			{err: crashErr},
			{err: crashErr},
		},
	}

	now := time.Unix(1000, 0)
	sup := Supervisor{
		Launcher:       launcher,
		CrashThreshold: 3,
		CrashWindow:    10 * time.Second,
		Sleep:          noopSleep,
		Now: func() time.Time {
			now = now.Add(time.Second)
			return now
		},
		Recover: func(_ context.Context, _ string) (string, error) {
			return "", recErr
		},
	}

	err := sup.Run(context.Background())
	if !errors.Is(err, recErr) || !errors.Is(err, ErrCrashLoop) {
		t.Fatalf("expected error wrapping both ErrCrashLoop and %v, got %v", recErr, err)
	}
}

func TestRunContextCancelTerminatesChildAndFallsBackToKill(t *testing.T) {
	block := make(chan struct{})
	launcher := &fakeLauncher{
		steps: []fakeStep{{block: block, ignoreTerm: true}},
	}

	ctx, cancel := context.WithCancel(context.Background())
	sup := Supervisor{
		Launcher:        launcher,
		ShutdownTimeout: 20 * time.Millisecond,
		Sleep:           noopSleep,
		OnEvent: func(ev Event) {
			if ev.Kind == EventStarted {
				cancel()
			}
		},
	}

	if err := sup.Run(ctx); err != nil {
		t.Fatalf("unexpected error on cancel: %v", err)
	}
	if len(launcher.procs) != 1 || !launcher.procs[0].terminated || !launcher.procs[0].killed {
		t.Fatalf("expected child process to be terminated then killed on timeout")
	}
}

func TestTailBufferPreservesValidUTF8OnOverflow(t *testing.T) {
	tb := newTailBuffer(8)
	// Write multi-byte UTF-8 characters exceeding limit.
	_, _ = tb.Write([]byte("éééééé"))
	got := tb.String()
	if !utf8.ValidString(got) {
		t.Fatalf("tailBuffer produced invalid UTF-8: %q", got)
	}
}
