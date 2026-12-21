package acp

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Transport is the bidirectional byte stream used by an ACP client.
type Transport interface {
	io.ReadWriteCloser
}

// DefaultCommand resolves the ACP agent command from KNIT_AGENT_CMD or defaults to ["agy", "acp"].
func DefaultCommand() []string {
	if raw := strings.TrimSpace(os.Getenv("KNIT_AGENT_CMD")); raw != "" {
		if fields := strings.Fields(raw); len(fields) > 0 {
			return fields
		}
	}
	return []string{"agy", "acp"}
}

// StdioTransport runs an ACP agent subprocess connected over stdin/stdout pipes.
type StdioTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser

	closeOnce sync.Once
	waitCh    chan error
}

// StartStdio spawns an ACP server process and attaches to its stdin/stdout.
func StartStdio(command []string, dir string, stderr io.Writer) (*StdioTransport, error) {
	if len(command) == 0 {
		return nil, errors.New("acp agent command is empty")
	}

	cmd := exec.Command(command[0], command[1:]...)
	if dir != "" {
		cmd.Dir = dir
	}
	if stderr != nil {
		cmd.Stderr = stderr
	} else {
		cmd.Stderr = io.Discard
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("start acp agent %q: %w", command[0], err)
	}

	t := &StdioTransport{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		waitCh: make(chan error, 1),
	}
	go func() {
		t.waitCh <- cmd.Wait()
	}()
	return t, nil
}

func (t *StdioTransport) Read(p []byte) (int, error) {
	return t.stdout.Read(p)
}

func (t *StdioTransport) Write(p []byte) (int, error) {
	return t.stdin.Write(p)
}

// Close closes stdio pipes and terminates the child process cleanly.
func (t *StdioTransport) Close() error {
	var closeErr error
	t.closeOnce.Do(func() {
		_ = t.stdin.Close()
		_ = t.stdout.Close()

		if t.cmd.Process != nil {
			_ = t.cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-t.waitCh:
			case <-time.After(2 * time.Second):
				_ = t.cmd.Process.Kill()
				<-t.waitCh
			}
		}
	})
	return closeErr
}
