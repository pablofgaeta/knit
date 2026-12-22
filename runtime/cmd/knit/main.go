package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/execx"
	"github.com/pablofgaeta/knit/runtime/internal/inspect"
	"github.com/pablofgaeta/knit/runtime/internal/paths"
	"github.com/pablofgaeta/knit/runtime/internal/theme"
	"github.com/pablofgaeta/knit/runtime/internal/userstore"
	"github.com/pablofgaeta/knit/runtime/internal/watchdog"
)

const version = "0.1.0-dev"

type exitCodeError struct {
	code int
	err  error
}

func (e exitCodeError) Error() string { return e.err.Error() }
func (e exitCodeError) Unwrap() error { return e.err }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "knit: %v\n", err)
		code := 1
		var exitErr exitCodeError
		if errors.As(err, &exitErr) {
			code = exitErr.code
		}
		os.Exit(code)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printUsage()
		return nil
	}

	ctx := context.Background()
	layout := paths.Resolve()
	runner := execx.OSRunner{}

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Println("knit", version)
		return nil
	case "-h", "--help", "help":
		printUsage()
		return nil
	case "inspect":
		return runInspect(ctx, layout, runner, args[1:])
	case "theme":
		return runTheme(ctx, layout, runner, args[1:])
	case "dev":
		return runDev(layout, args[1:])
	case "run":
		return runSupervisor(ctx, layout, runner, args[1:])
	case "user":
		return runUser(ctx, layout, runner, args[1:])
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func runInspect(ctx context.Context, layout paths.Layout, runner execx.Runner, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: knit inspect <state|ipc|shot> ...")
	}

	insp := inspect.Inspector{
		Runner:      runner,
		DevPathFile: layout.DevPathFile(),
		ConfigEnv:   os.Getenv("QUICKSHELL_CONFIG"),
	}

	switch args[0] {
	case "state":
		report := insp.State(ctx)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)

	case "ipc":
		if len(args) < 2 {
			return errors.New("usage: knit inspect ipc <method> [args...]")
		}
		out, err := insp.IPC(ctx, args[1], args[2:]...)
		if err != nil {
			return err
		}
		if out != "" {
			fmt.Println(out)
		}
		return nil

	case "shot":
		var opts inspect.ShotOptions
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--bar":
				opts.BarOnly = true
			case "--region":
				if i+1 >= len(args) {
					return errors.New("--region requires an argument")
				}
				i++
				opts.Region = args[i]
			default:
				opts.OutputPath = args[i]
			}
		}
		outPath, err := insp.Shot(ctx, opts)
		if err != nil {
			return err
		}
		fmt.Println(outPath)
		return nil

	default:
		return fmt.Errorf("unknown inspect subcommand %q", args[0])
	}
}

func runTheme(ctx context.Context, layout paths.Layout, runner execx.Runner, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: knit theme <light|dark> [wallpaper-path]")
	}
	wallpaper := ""
	if len(args) >= 2 {
		wallpaper = args[1]
	}

	defaults := theme.LoadDefaults(layout.DefaultsFile())
	lightWP := os.Getenv("KNIT_LIGHT_WALLPAPER")
	if lightWP == "" {
		lightWP = defaults.LightWallpaper
	}
	darkWP := os.Getenv("KNIT_DARK_WALLPAPER")
	if darkWP == "" {
		darkWP = defaults.DarkWallpaper
	}

	applier := theme.Applier{
		Runner:         runner,
		LightWallpaper: lightWP,
		DarkWallpaper:  darkWP,
	}
	return applier.Apply(ctx, theme.Scheme(args[0]), wallpaper)
}

func runDev(layout paths.Layout, args []string) error {
	dir := ""
	if len(args) > 0 {
		dir = args[0]
	} else {
		dir = detectShellDir()
	}

	if dir == "" {
		return errors.New("could not find shell.qml; pass a shell directory explicitly")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(absDir, "shell.qml")); err != nil {
		return fmt.Errorf("shell.qml not found in %s", absDir)
	}
	_ = os.MkdirAll(layout.StateDir, 0o755)

	wasActive := exec.Command("systemctl", "--user", "is-active", "--quiet", "quickshell.service").Run() == nil
	if wasActive {
		_ = exec.Command("systemctl", "--user", "stop", "quickshell.service").Run()
		defer func() {
			_ = exec.Command("systemctl", "--user", "start", "quickshell.service").Run()
		}()
	}

	if err := paths.EnsurePrivateDir(layout.RuntimeDir); err != nil {
		return err
	}
	devFile := layout.DevPathFile()
	if err := os.WriteFile(devFile, []byte(absDir), 0o600); err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(devFile)
	}()

	cmd := exec.Command("qs", "-p", absDir)
	env := append(os.Environ(), "KNIT_RUNTIME_DIR="+layout.RuntimeDir)
	if os.Getenv("QT_QPA_PLATFORMTHEME") == "" {
		env = append(env, "QT_QPA_PLATFORMTHEME=xdgdesktopportal")
	}
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	doneCh := make(chan error, 1)
	go func() { doneCh <- cmd.Wait() }()

	select {
	case <-sigCh:
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-doneCh:
		case <-sigCh:
			_ = cmd.Process.Kill()
			<-doneCh
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-doneCh
		}
		return nil
	case err := <-doneCh:
		return err
	}
}

func runSupervisor(ctx context.Context, layout paths.Layout, runner execx.Runner, args []string) error {
	_ = os.MkdirAll(layout.StateDir, 0o755)

	store := userstore.Store{Layout: layout, Runner: runner}
	if _, initErr := store.Init(ctx); initErr != nil {
		fmt.Fprintf(os.Stderr, "knit: warning: failed to initialize user store: %v\n", initErr)
	}

	shellDir := ""
	if len(args) > 0 {
		absDir, err := filepath.Abs(args[0])
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(absDir, "shell.qml")); err != nil {
			return fmt.Errorf("shell.qml not found in %s", absDir)
		}
		shellDir = absDir
		if err := paths.EnsurePrivateDir(layout.RuntimeDir); err != nil {
			return err
		}
		devFile := layout.DevPathFile()
		if err := os.WriteFile(devFile, []byte(absDir), 0o600); err != nil {
			return err
		}
		defer func() {
			_ = os.Remove(devFile)
		}()
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sup := watchdog.Supervisor{
		ShellDir:   shellDir,
		RuntimeDir: layout.RuntimeDir,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		Recover: func(recCtx context.Context, stderrTail string) (string, error) {
			reason := summarizeRecoveryReason(stderrTail)
			res, err := store.Recover(recCtx, reason)
			if err != nil {
				return "", err
			}
			reloadHyprland(recCtx, runner)
			return fmt.Sprintf("%s -> %s", res.Action, res.RestoredSnapshot), nil
		},
		OnEvent: func(ev watchdog.Event) {
			switch ev.Kind {
			case watchdog.EventCrashLoop:
				fmt.Fprintf(os.Stderr, "knit: crash loop detected, attempting automatic recovery\n")
			case watchdog.EventRecovered:
				fmt.Fprintf(os.Stderr, "knit: recovered overlay (%s); restarting shell\n", ev.Recovery)
			case watchdog.EventRecoveryError:
				fmt.Fprintf(os.Stderr, "knit: automatic recovery failed: %v\n", ev.Err)
			}
		},
	}

	err := sup.Run(sigCtx)
	if errors.Is(err, watchdog.ErrCrashLoop) {
		// Exit code 2 signals systemd RestartPreventExitStatus so it does not spin forever.
		return exitCodeError{code: 2, err: err}
	}
	return err
}

func runUser(ctx context.Context, layout paths.Layout, runner execx.Runner, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: knit user <init|status|preview|keep [message]|undo>")
	}
	store := userstore.Store{Layout: layout, Runner: runner}

	switch args[0] {
	case "init":
		st, err := store.Init(ctx)
		if err != nil {
			return err
		}
		return printJSON(st)
	case "status":
		st, err := store.Status()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "preview":
		st, err := store.Preview(ctx)
		if err != nil {
			return err
		}
		reloadLiveDesktop(ctx, layout, runner, "")
		return printJSON(st)
	case "keep":
		msg := strings.Join(args[1:], " ")
		id, err := store.Keep(ctx, msg)
		if err != nil {
			return err
		}
		reloadLiveDesktop(ctx, layout, runner, "")
		fmt.Println(id)
		return nil
	case "undo":
		id, err := store.Undo(ctx)
		if err != nil {
			return err
		}
		reloadLiveDesktop(ctx, layout, runner, "")
		fmt.Println(id)
		return nil
	default:
		return fmt.Errorf("unknown user subcommand %q", args[0])
	}
}

func reloadLiveDesktop(ctx context.Context, layout paths.Layout, runner execx.Runner, shellDir string) {
	cfgEnv := shellDir
	if cfgEnv == "" {
		cfgEnv = os.Getenv("QUICKSHELL_CONFIG")
	}
	insp := inspect.Inspector{
		Runner:      runner,
		DevPathFile: layout.DevPathFile(),
		ConfigEnv:   cfgEnv,
	}
	_, _ = insp.IPC(ctx, "reload")
	reloadHyprland(ctx, runner)
}

func reloadHyprland(ctx context.Context, runner execx.Runner) {
	if os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		return
	}
	if _, err := runner.LookPath("hyprctl"); err != nil {
		return
	}
	_, _ = runner.Run(ctx, "hyprctl", "reload")
}

func summarizeRecoveryReason(stderrTail string) string {
	lines := strings.Split(strings.TrimSpace(stderrTail), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			runes := []rune(line)
			if len(runes) > 160 {
				line = string(runes[:160])
			}
			return "auto-reverted after crash loop: " + line
		}
	}
	return "auto-reverted after crash loop"
}

func detectShellDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	for _, candidate := range []string{
		filepath.Join(cwd, "shell"),
		cwd,
	} {
		if _, err := os.Stat(filepath.Join(candidate, "shell.qml")); err == nil {
			return candidate
		}
	}
	return ""
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printUsage() {
	fmt.Print(`knit — runtime CLI for the knit NixOS desktop

Usage:
  knit inspect state
  knit inspect ipc <method> [args...]
  knit inspect shot [output.png] [--bar | --region "X,Y WxH"]
  knit theme <light|dark> [wallpaper-path]
  knit dev [shell-dir]
  knit run [shell-dir]
  knit user <init|status|preview|keep [message]|undo>
  knit version
`)
}
