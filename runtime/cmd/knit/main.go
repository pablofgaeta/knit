package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
	"github.com/pablofgaeta/knit/runtime/internal/daemon"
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
	case "ask":
		return runAsk(ctx, layout, args[1:])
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

	srv := daemon.NewServer(daemon.Config{
		SocketPath: layout.SocketFile(),
		WorkDir:    layout.DraftDir(),
		AuthMethod: os.Getenv("KNIT_AGENT_AUTH_METHOD"),
		Overlay:    store,
		OnOverlayChanged: func(c context.Context) {
			reloadLiveDesktop(c, layout, runner, shellDir)
		},
	})
	daemonCtx, cancelDaemon := context.WithCancel(sigCtx)
	defer cancelDaemon()
	daemonDone := make(chan error, 1)
	go func() {
		if srvErr := srv.Serve(daemonCtx); srvErr != nil && daemonCtx.Err() == nil {
			fmt.Fprintf(os.Stderr, "knit: daemon socket error: %v\n", srvErr)
			daemonDone <- srvErr
			return
		}
		daemonDone <- nil
	}()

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
				srv.NotifyWatchdog(string(ev.Kind), "", ev.StderrTail)
			case watchdog.EventRecovered:
				fmt.Fprintf(os.Stderr, "knit: recovered overlay (%s); restarting shell\n", ev.Recovery)
				srv.NotifyWatchdog(string(ev.Kind), ev.Recovery, ev.StderrTail)
			case watchdog.EventRecoveryError:
				fmt.Fprintf(os.Stderr, "knit: automatic recovery failed: %v\n", ev.Err)
				srv.NotifyWatchdog(string(ev.Kind), ev.Err.Error(), ev.StderrTail)
			}
		},
	}

	err := sup.Run(sigCtx)
	cancelDaemon()
	<-daemonDone
	if errors.Is(err, watchdog.ErrCrashLoop) {
		// Exit code 2 signals systemd RestartPreventExitStatus so it does not spin forever.
		return exitCodeError{code: 2, err: err}
	}
	return err
}

func runAsk(ctx context.Context, layout paths.Layout, args []string) error {
	var images []string
	var promptParts []string
	parsingFlags := true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if parsingFlags {
			if arg == "--" {
				parsingFlags = false
				continue
			}
			if arg == "--image" {
				if i+1 >= len(args) {
					return errors.New("--image requires a file path")
				}
				i++
				absImg, err := filepath.Abs(args[i])
				if err != nil {
					return err
				}
				images = append(images, absImg)
				continue
			}
			if strings.HasPrefix(arg, "--image=") {
				raw := strings.TrimPrefix(arg, "--image=")
				if raw == "" {
					return errors.New("--image requires a file path")
				}
				absImg, err := filepath.Abs(raw)
				if err != nil {
					return err
				}
				images = append(images, absImg)
				continue
			}
		}
		promptParts = append(promptParts, arg)
	}
	promptText := strings.TrimSpace(strings.Join(promptParts, " "))
	if promptText == "" && len(images) == 0 {
		return errors.New("usage: knit ask [--image <path>]... <prompt>")
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Prefer the persistent daemon socket hosted by `knit run` when available.
	if conn, err := net.Dial("unix", layout.SocketFile()); err == nil {
		defer conn.Close()
		return askViaDaemon(sigCtx, conn, promptText, images)
	}

	return askDirectACP(sigCtx, layout, promptText, images)
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

type stdinLine struct {
	text string
	err  error
}

type linePromptReader struct {
	mu        sync.Mutex
	r         io.Reader
	startOnce sync.Once
	closeOnce sync.Once
	done      chan struct{}
	lines     chan stdinLine
}

func newLinePromptReader(r io.Reader) *linePromptReader {
	return &linePromptReader{
		r:    r,
		done: make(chan struct{}),
	}
}

func (p *linePromptReader) Close() {
	p.closeOnce.Do(func() {
		close(p.done)
	})
}

func (p *linePromptReader) readLine(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	select {
	case <-p.done:
		return "", io.EOF
	default:
	}
	p.startOnce.Do(func() {
		p.lines = make(chan stdinLine)
		go func() {
			defer close(p.lines)
			br := bufio.NewReader(p.r)
			for {
				line, err := br.ReadString('\n')
				select {
				case p.lines <- stdinLine{text: line, err: err}:
				case <-p.done:
					return
				}
				if err != nil {
					return
				}
			}
		}()
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-p.done:
		return "", io.EOF
	case res, ok := <-p.lines:
		if !ok {
			return "", io.EOF
		}
		if res.err != nil && res.text == "" {
			return "", res.err
		}
		return res.text, nil
	}
}

func askViaDaemon(ctx context.Context, conn net.Conn, text string, images []string) error {
	return askViaDaemonIO(ctx, conn, os.Stdin, os.Stdout, os.Stderr, text, images)
}

func askViaDaemonIO(ctx context.Context, conn net.Conn, stdin io.Reader, stdout, stderr io.Writer, text string, images []string) error {
	stderr = &lockedWriter{w: stderr}

	var writeMu sync.Mutex
	writeCmd := func(cmd daemon.Command, timeout time.Duration) error {
		payload, err := json.Marshal(cmd)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		if timeout > 0 {
			_ = conn.SetWriteDeadline(time.Now().Add(timeout))
			defer func() { _ = conn.SetWriteDeadline(time.Time{}) }()
		}
		_, err = conn.Write(append(payload, '\n'))
		return err
	}

	if err := writeCmd(daemon.Command{
		Type:   "prompt",
		Text:   text,
		Images: images,
	}, 2*time.Second); err != nil {
		return err
	}

	type daemonMsg struct {
		ev  daemon.Event
		err error
	}

	done := make(chan struct{})
	evCh := make(chan daemonMsg, 32)
	var readWG sync.WaitGroup
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		defer close(evCh)
		reader := bufio.NewReaderSize(conn, 64*1024)
		for {
			line, err := reader.ReadBytes('\n')
			if len(strings.TrimSpace(string(line))) > 0 {
				var ev daemon.Event
				if uErr := json.Unmarshal(line, &ev); uErr == nil {
					select {
					case evCh <- daemonMsg{ev: ev}:
					case <-done:
						return
					}
				}
			}
			if err != nil {
				select {
				case evCh <- daemonMsg{err: err}:
				case <-done:
				}
				return
			}
		}
	}()

	promptReader := newLinePromptReader(stdin)
	pendingPerms := make(map[string]context.CancelFunc)
	var permWG sync.WaitGroup
	permSeq := 0

	cancelAllPerms := func() {
		for id, cancelFn := range pendingPerms {
			cancelFn()
			delete(pendingPerms, id)
		}
	}

	defer func() {
		cancelAllPerms()
		promptReader.Close()
		permWG.Wait()
		close(done)
		_ = conn.Close()
		readWG.Wait()
	}()

	for {
		select {
		case <-ctx.Done():
			cancelAllPerms()
			permWG.Wait()
			_ = writeCmd(daemon.Command{Type: "cancel"}, 500*time.Millisecond)
			return ctx.Err()

		case msg, ok := <-evCh:
			if !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return io.EOF
			}
			if msg.err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return msg.err
			}

			ev := msg.ev
			switch ev.Type {
			case "update":
				printSessionUpdate(stdout, stderr, ev.Update)

			case "state":
				stillPending := make(map[string]bool, len(ev.PendingPermissions)+1)
				for _, p := range ev.PendingPermissions {
					if p.RequestID != "" {
						stillPending[p.RequestID] = true
					}
				}
				if ev.PendingPermission != nil && ev.PendingPermission.RequestID != "" {
					stillPending[ev.PendingPermission.RequestID] = true
				}
				hasPending := len(ev.PendingPermissions) > 0 || ev.PendingPermission != nil
				for id, cancelFn := range pendingPerms {
					if strings.HasPrefix(id, "anon-") {
						if !hasPending {
							cancelFn()
							delete(pendingPerms, id)
						}
						continue
					}
					if !stillPending[id] {
						cancelFn()
						delete(pendingPerms, id)
					}
				}

			case "permission_request":
				key := ev.RequestID
				if key != "" {
					if _, exists := pendingPerms[key]; exists {
						continue
					}
				} else {
					permSeq++
					key = fmt.Sprintf("anon-%d", permSeq)
				}
				pCtx, pCancel := context.WithCancel(ctx)
				pendingPerms[key] = pCancel
				permWG.Add(1)
				go func(pCtx context.Context, ev daemon.Event) {
					defer permWG.Done()
					optID, cancelled := promptTerminalPermission(pCtx, promptReader, stderr, ev.ToolCall, ev.Options)
					if pCtx.Err() != nil || ctx.Err() != nil {
						return
					}
					_ = writeCmd(daemon.Command{
						Type:      "permission",
						RequestID: ev.RequestID,
						OptionID:  optID,
						Cancelled: cancelled,
					}, 500*time.Millisecond)
				}(pCtx, ev)

			case "prompt_done":
				fmt.Fprintln(stdout)
				if ev.Error != "" {
					return errors.New(ev.Error)
				}
				return nil

			case "error":
				return errors.New(ev.Error)
			}
		}
	}
}

func askDirectACP(ctx context.Context, layout paths.Layout, text string, images []string) error {
	workDir := layout.DraftDir()
	if _, err := os.Stat(workDir); err != nil {
		workDir, _ = os.Getwd()
	}

	blocks := make([]acp.ContentBlock, 0, 1+len(images))
	if text != "" {
		blocks = append(blocks, acp.TextBlock(text))
	}
	for _, img := range images {
		blk, err := acp.ImageFileBlock(img)
		if err != nil {
			return err
		}
		blocks = append(blocks, blk)
	}

	tr, err := acp.StartStdio(acp.DefaultCommand(), workDir, os.Stderr)
	if err != nil {
		return err
	}

	promptReader := newLinePromptReader(os.Stdin)
	defer promptReader.Close()
	safeStderr := &lockedWriter{w: os.Stderr}
	client, err := acp.NewClient(acp.ClientOptions{
		Transport: tr,
		OnUpdate: func(u acp.SessionUpdate) {
			printSessionUpdate(os.Stdout, safeStderr, &u)
		},
		OnPermission: func(pCtx context.Context, req acp.PermissionRequest) (acp.PermissionResponse, error) {
			reqCtx, cancel := context.WithCancel(pCtx)
			stop := context.AfterFunc(ctx, cancel)
			defer func() {
				stop()
				cancel()
			}()
			optID, cancelled := promptTerminalPermission(reqCtx, promptReader, safeStderr, &req.ToolCall, req.Options)
			if cancelled || optID == "" {
				return acp.CancelPermission(), nil
			}
			return acp.SelectPermission(optID), nil
		},
	})
	if err != nil {
		_ = tr.Close()
		return err
	}
	defer client.Close()

	initRes, err := client.Initialize(ctx)
	if err != nil {
		return err
	}

	sess, err := client.NewSession(ctx, acp.NewSessionParams{CWD: workDir})
	if err != nil {
		var rpcErr *acp.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == acp.ErrAuthRequiredCode && len(initRes.AuthMethods) > 0 {
			methodID := os.Getenv("KNIT_AGENT_AUTH_METHOD")
			if methodID == "" {
				methodID = initRes.AuthMethods[0].ID
			}
			if authErr := client.Authenticate(ctx, methodID); authErr != nil {
				return fmt.Errorf("authenticate (%s): %w", methodID, authErr)
			}
			sess, err = client.NewSession(ctx, acp.NewSessionParams{CWD: workDir})
		}
	}
	if err != nil {
		return err
	}

	_, err = client.Prompt(ctx, acp.PromptParams{
		SessionID: sess.SessionID,
		Prompt:    blocks,
	})
	fmt.Println()
	return err
}

func printSessionUpdate(stdout, stderr io.Writer, u *acp.SessionUpdate) {
	if u == nil {
		return
	}
	switch u.Kind {
	case "agent_message_chunk":
		if u.Content != nil && u.Content.Text != "" {
			fmt.Fprint(stdout, u.Content.Text)
		}
	case "tool_call":
		if u.Title != "" {
			fmt.Fprintf(stderr, "\n[tool] %s\n", u.Title)
		}
	}
}

func promptTerminalPermission(ctx context.Context, pr *linePromptReader, stderr io.Writer, tc *acp.PermissionToolCall, options []acp.PermissionOption) (string, bool) {
	pr.mu.Lock()
	defer pr.mu.Unlock()

	if ctx.Err() != nil {
		return "", true
	}

	title := "tool call"
	if tc != nil && tc.Title != "" {
		title = tc.Title
	}
	fmt.Fprintf(stderr, "\nknit: permission requested for %s\n", title)
	for i, opt := range options {
		fmt.Fprintf(stderr, "  [%d] %s (%s)\n", i+1, opt.Name, opt.OptionID)
	}
	fmt.Fprintf(stderr, "Choose option number (or Enter to cancel): ")

	line, err := pr.readLine(ctx)
	if err != nil {
		return "", true
	}

	choice := strings.TrimSpace(line)
	if choice == "" {
		return "", true
	}
	idx, err := strconv.Atoi(choice)
	if err == nil && idx >= 1 && idx <= len(options) {
		return options[idx-1].OptionID, false
	}
	return "", true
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
  knit ask [--image <path>]... <prompt>
  knit user <init|status|preview|keep [message]|undo>
  knit version
`)
}
