package inspect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type call struct {
	name string
	args []string
}

type fakeRunner struct {
	calls     []call
	responses map[string]struct {
		out []byte
		err error
	}
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, call{name: name, args: args})
	key := name + " " + strings.Join(args, " ")
	if resp, ok := f.responses[key]; ok {
		return resp.out, resp.err
	}
	return nil, nil
}

func (f *fakeRunner) LookPath(name string) (string, error) {
	return "/usr/bin/" + name, nil
}

func TestIPCFallsBackWhenDevPathIsStale(t *testing.T) {
	devFile := filepath.Join(t.TempDir(), "knit-dev.path")
	if err := os.WriteFile(devFile, []byte("/stale/shell"), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{
		responses: map[string]struct {
			out []byte
			err error
		}{
			"qs ipc -p /stale/shell call agent state": {err: errors.New("not running")},
			"qs ipc call agent state":                 {out: []byte(`{"colorScheme":"dark"}`)},
		},
	}

	insp := Inspector{Runner: runner, DevPathFile: devFile}
	got, err := insp.IPC(context.Background(), "state")
	if err != nil {
		t.Fatalf("expected fallback to succeed, got error: %v", err)
	}
	if got != `{"colorScheme":"dark"}` {
		t.Fatalf("unexpected ipc response: %s", got)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("expected 2 qs attempts, got %d", len(runner.calls))
	}
}

func TestShotBarExtractsShellBarGeometry(t *testing.T) {
	layers := `{"DP-3":{"levels":{"2":[{"namespace":"shell-bar","x":0,"y":0,"w":1920,"h":44}]}}}`
	runner := &fakeRunner{
		responses: map[string]struct {
			out []byte
			err error
		}{
			"hyprctl layers -j": {out: []byte(layers)},
		},
	}

	insp := Inspector{Runner: runner}
	outPath, err := insp.Shot(context.Background(), ShotOptions{
		OutputPath: "/tmp/test-bar.png",
		BarOnly:    true,
	})
	if err != nil {
		t.Fatalf("shot failed: %v", err)
	}
	if outPath != "/tmp/test-bar.png" {
		t.Fatalf("unexpected output path: %s", outPath)
	}

	last := runner.calls[len(runner.calls)-1]
	want := "grim -g 0,0 1920x44 /tmp/test-bar.png"
	got := last.name + " " + strings.Join(last.args, " ")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestInspectorRespectsNoneBackends(t *testing.T) {
	runner := &fakeRunner{}
	insp := Inspector{
		Runner:     runner,
		Compositor: "none",
		Shell:      "none",
	}

	report := insp.State(context.Background())
	if string(report.Monitors) != "null" || string(report.Shell) != "null" {
		t.Fatalf("expected null report fields when backends disabled, got %+v", report)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("expected zero external commands, got %v", runner.calls)
	}

	if _, err := insp.IPC(context.Background(), "state"); err == nil {
		t.Fatal("expected IPC error when shell backend is none")
	}

	outPath, err := insp.Shot(context.Background(), ShotOptions{OutputPath: "/tmp/shot.png", BarOnly: true})
	if err != nil {
		t.Fatalf("shot failed: %v", err)
	}
	if outPath != "/tmp/shot.png" {
		t.Fatalf("outPath = %q, want /tmp/shot.png", outPath)
	}
	for _, c := range runner.calls {
		if c.name == "hyprctl" {
			t.Fatalf("expected Shot with Compositor=none not to call hyprctl, got %v", runner.calls)
		}
	}
}
