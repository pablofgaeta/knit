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

	"github.com/pablofgaeta/knit/runtime/internal/execx"
	"github.com/pablofgaeta/knit/runtime/internal/inspect"
	"github.com/pablofgaeta/knit/runtime/internal/paths"
	"github.com/pablofgaeta/knit/runtime/internal/theme"
	"github.com/pablofgaeta/knit/runtime/internal/userstore"
)

const version = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "knit: %v\n", err)
		os.Exit(1)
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
		return runTheme(ctx, runner, args[1:])
	case "dev":
		return runDev(layout, args[1:])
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

func runTheme(ctx context.Context, runner execx.Runner, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: knit theme <light|dark> [wallpaper-path]")
	}
	wallpaper := ""
	if len(args) >= 2 {
		wallpaper = args[1]
	}

	applier := theme.Applier{
		Runner:         runner,
		LightWallpaper: os.Getenv("KNIT_LIGHT_WALLPAPER"),
		DarkWallpaper:  os.Getenv("KNIT_DARK_WALLPAPER"),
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

	wasActive := exec.Command("systemctl", "--user", "is-active", "--quiet", "quickshell.service").Run() == nil
	if wasActive {
		_ = exec.Command("systemctl", "--user", "stop", "quickshell.service").Run()
	}

	devFile := layout.DevPathFile()
	if err := os.WriteFile(devFile, []byte(absDir), 0o600); err != nil {
		return err
	}

	cleanup := func() {
		_ = os.Remove(devFile)
		if wasActive {
			_ = exec.Command("systemctl", "--user", "start", "quickshell.service").Run()
		}
	}
	defer cleanup()

	cmd := exec.Command("qs", "-p", absDir)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	doneCh := make(chan error, 1)
	go func() { doneCh <- cmd.Wait() }()

	select {
	case <-sigCh:
		_ = cmd.Process.Signal(syscall.SIGTERM)
		<-doneCh
		return nil
	case err := <-doneCh:
		return err
	}
}

func runUser(ctx context.Context, layout paths.Layout, runner execx.Runner, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: knit user <init|status|keep|undo>")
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
	case "keep":
		msg := strings.Join(args[1:], " ")
		id, err := store.Keep(ctx, msg)
		if err != nil {
			return err
		}
		fmt.Println(id)
		return nil
	case "undo":
		id, err := store.Undo(ctx)
		if err != nil {
			return err
		}
		fmt.Println(id)
		return nil
	default:
		return fmt.Errorf("unknown user subcommand %q", args[0])
	}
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
  knit user <init|status|keep [message]|undo>
  knit version
`)
}
