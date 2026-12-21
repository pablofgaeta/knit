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

// StdioTransport runs an ACP agent subprocess connected over OS pipes owned by the parent.
type StdioTransport struct {
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File

	closeOnce sync.Once
}

// StartStdio spawns an ACP server process using explicit os.Pipe pairs so cmd.Wait()
// never races with concurrent stdout reads or drops trailing bytes on exit.
// Reaping is deferred to Close() so the child PID cannot be recycled before Close() signals -pid.
func StartStdio(command []string, dir string, stderr io.Writer) (*StdioTransport, error) {
	if len(command) == 0 {
		return nil, errors.New("acp agent command is empty")
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}

	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin = inR
	cmd.Stdout = outW
	if dir != "" {
		cmd.Dir = dir
	}
	if stderr != nil {
		cmd.Stderr = stderr
	} else {
		cmd.Stderr = io.Discard
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
		return nil, fmt.Errorf("start acp agent %q: %w", command[0], err)
	}

	// Close child ends in parent so EOF is observed cleanly when the child exits.
	_ = inR.Close()
	_ = outW.Close()

	return &StdioTransport{
		cmd:    cmd,
		stdin:  inW,
		stdout: outR,
	}, nil
}

func (t *StdioTransport) Read(p []byte) (int, error) {
	return t.stdout.Read(p)
}

func (t *StdioTransport) Write(p []byte) (int, error) {
	return t.stdin.Write(p)
}

// Close closes stdio pipes, terminates the child process group, and reaps the child process.
func (t *StdioTransport) Close() error {
	t.closeOnce.Do(func() {
		_ = t.stdin.Close()

		if t.cmd.Process != nil {
			pid := t.cmd.Process.Pid
			_ = syscall.Kill(-pid, syscall.SIGTERM)

			waitCh := make(chan error, 1)
			go func() {
				waitCh <- t.cmd.Wait()
			}()

			select {
			case <-waitCh:
			case <-time.After(2 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				<-waitCh
			}
		}

		_ = t.stdout.Close()
	})
	return nil
}
