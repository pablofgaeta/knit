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
	"github.com/pablofgaeta/knit/runtime/internal/config"
	"github.com/pablofgaeta/knit/runtime/internal/daemon"
	"github.com/pablofgaeta/knit/runtime/internal/execx"
	"github.com/pablofgaeta/knit/runtime/internal/inspect"
	"github.com/pablofgaeta/knit/runtime/internal/paths"
	"github.com/pablofgaeta/knit/runtime/internal/policy"
	"github.com/pablofgaeta/knit/runtime/internal/theme"
	"github.com/pablofgaeta/knit/runtime/internal/transcript"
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
	case "logs":
		return runLogs(layout, args[1:])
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

	cfg := config.Load(layout.DefaultsFile())
	insp := inspect.Inspector{
		Runner:      runner,
		Compositor:  cfg.Compositor,
		Shell:       cfg.Shell,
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
		var (
			opts      inspect.ShotOptions
			hasOutput bool
		)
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
				if strings.HasPrefix(args[i], "-") {
					return fmt.Errorf("unknown shot flag %q", args[i])
				}
				if hasOutput {
					return fmt.Errorf("unexpected extra shot argument %q", args[i])
				}
				hasOutput = true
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
	osOnly := false
	pos := make([]string, 0, len(args))
	for _, arg := range args {
		switch {
		case arg == "--os-only":
			osOnly = true
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown theme flag %q", arg)
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) < 1 || len(pos) > 2 {
		return errors.New("usage: knit theme [--os-only] <light|dark> [wallpaper-path]")
	}
	scheme := theme.Scheme(pos[0])
	if scheme != theme.Light && scheme != theme.Dark {
		return fmt.Errorf("invalid theme scheme %q: expected light or dark", pos[0])
	}
	wallpaper := ""
	if len(pos) == 2 {
		wallpaper = pos[1]
	}

	cfg := config.Load(layout.DefaultsFile())
	return applyTheme(ctx, layout, runner, cfg, scheme, wallpaper, osOnly)
}

func applyTheme(ctx context.Context, layout paths.Layout, runner execx.Runner, cfg config.Config, scheme theme.Scheme, wallpaper string, osOnly bool) error {
	if !osOnly && cfg.Shell != config.ShellNone {
		insp := inspect.Inspector{
			Runner:      runner,
			Compositor:  cfg.Compositor,
			Shell:       cfg.Shell,
			DevPathFile: layout.DevPathFile(),
			ConfigEnv:   os.Getenv("QUICKSHELL_CONFIG"),
		}
		if wallpaper != "" {
			_, _ = insp.IPC(ctx, "setWallpaper", string(scheme), wallpaper)
		}
		if out, err := insp.IPC(ctx, "setTheme", string(scheme)); err == nil && !strings.Contains(out, `"error"`) {
			return nil
		}
	}

	lightWP := os.Getenv("KNIT_LIGHT_WALLPAPER")
	if lightWP == "" {
		lightWP = cfg.LightWallpaper
	}
	darkWP := os.Getenv("KNIT_DARK_WALLPAPER")
	if darkWP == "" {
		darkWP = cfg.DarkWallpaper
	}

	applier := theme.Applier{
		Runner:         runner,
		Compositor:     cfg.Compositor,
		LightWallpaper: lightWP,
		DarkWallpaper:  darkWP,
	}
	return applier.Apply(ctx, scheme, wallpaper)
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

	activeService := detectActiveUserService()
	if activeService != "" {
		_ = exec.Command("systemctl", "--user", "stop", activeService).Run()
		defer func() {
			_ = exec.Command("systemctl", "--user", "start", activeService).Run()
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
	}

	cfg := config.Load(layout.DefaultsFile())
	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	return runSupervisorWith(sigCtx, layout, runner, cfg, shellDir)
}

func runSupervisorWith(ctx context.Context, layout paths.Layout, runner execx.Runner, cfg config.Config, shellDir string) error {
	_ = os.MkdirAll(layout.StateDir, 0o755)
	if shellDir != "" {
		cfg.Shell = config.ShellQuickshell
	}

	contextSpec := buildContextSpec(layout, cfg, shellDir)
	store := userstore.Store{
		Layout:  layout,
		Runner:  runner,
		Context: &contextSpec,
	}
	if _, initErr := store.Init(ctx); initErr != nil {
		fmt.Fprintf(os.Stderr, "knit: warning: failed to initialize user store: %v\n", initErr)
		if syncErr := store.SyncContext(contextSpec); syncErr != nil {
			fmt.Fprintf(os.Stderr, "knit: warning: failed to sync draft/AGENTS.md: %v\n", syncErr)
		}
	}

	if shellDir != "" {
		if err := paths.EnsurePrivateDir(layout.RuntimeDir); err != nil {
			return err
		}
		devFile := layout.DevPathFile()
		if err := os.WriteFile(devFile, []byte(shellDir), 0o600); err != nil {
			return err
		}
		defer func() {
			_ = os.Remove(devFile)
		}()
	}

	eval := policy.NewEvaluator(policy.Config{
		Mode:      cfg.Agent.ApprovalPolicy,
		DraftDir:  layout.DraftDir(),
		FlakePath: contextSpec.FlakePath,
		ShellDir:  contextSpec.ShellDir,
	})

	transcripts := transcript.NewStore(transcript.Config{
		Dir: layout.TranscriptsDir(),
	})
	_ = transcripts.Prune("")

	srv := daemon.NewServer(daemon.Config{
		SocketPath:             layout.SocketFile(),
		WorkDir:                layout.DraftDir(),
		AuthMethod:             os.Getenv("KNIT_AGENT_AUTH_METHOD"),
		AgentCommand:           cfg.EffectiveAgentCommand(os.Getenv("KNIT_AGENT_CMD")),
		SessionMode:            cfg.EffectiveSessionMode(os.Getenv("KNIT_AGENT_MODE")),
		AgentModel:             cfg.EffectiveAgentModel(os.Getenv("KNIT_AGENT_MODEL")),
		Policy:                 eval,
		AutoPreview:            cfg.AutoPreviewEnabled(),
		DigestFn:               store.Digest,
		ActiveDigestFn:         store.ActiveDigest,
		LatestSnapshotDigestFn: store.LatestSnapshotDigest,
		Overlay:                store,
		OnOverlayChanged: func(c context.Context, ch userstore.OverlayChanges) {
			reloadLiveDesktop(c, layout, runner, cfg, shellDir, ch)
		},
		Transcripts: transcripts,
	})
	daemonCtx, cancelDaemon := context.WithCancel(ctx)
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

	if cfg.Shell == config.ShellNone && shellDir == "" {
		return <-daemonDone
	}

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
			if cfg.Compositor != config.CompositorNone {
				reloadHyprland(recCtx, runner)
			}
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

	err := sup.Run(ctx)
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
	var (
		pendingAuthID     string
		pendingAuthCancel context.CancelFunc
	)

	cancelAllPerms := func() {
		for id, cancelFn := range pendingPerms {
			cancelFn()
			delete(pendingPerms, id)
		}
		if pendingAuthCancel != nil {
			pendingAuthCancel()
			pendingAuthCancel = nil
			pendingAuthID = ""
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
				if pendingAuthCancel != nil {
					if ev.PendingAuth == nil || (pendingAuthID != "" && ev.PendingAuth.RequestID != pendingAuthID) {
						pendingAuthCancel()
						pendingAuthCancel = nil
						pendingAuthID = ""
					}
				}

			case "auth_request":
				if pendingAuthCancel != nil && pendingAuthID == ev.RequestID {
					continue
				}
				if pendingAuthCancel != nil {
					pendingAuthCancel()
				}
				aCtx, aCancel := context.WithCancel(ctx)
				pendingAuthCancel = aCancel
				pendingAuthID = ev.RequestID
				permWG.Add(1)
				go func(aCtx context.Context, ev daemon.Event) {
					defer permWG.Done()
					methodID, cancelled := promptTerminalAuth(aCtx, promptReader, stderr, ev.AgentName, ev.AuthMethods)
					if aCtx.Err() != nil || ctx.Err() != nil {
						return
					}
					_ = writeCmd(daemon.Command{
						Type:      "auth",
						RequestID: ev.RequestID,
						MethodID:  methodID,
						Cancelled: cancelled,
					}, 500*time.Millisecond)
				}(aCtx, ev)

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

			case "auth_status":
				switch ev.Kind {
				case "authenticating":
					if ev.AuthName != "" {
						fmt.Fprintf(stderr, "[auth] Sign in (%s) in your browser...\n", ev.AuthName)
					} else {
						fmt.Fprintln(stderr, "[auth] Sign in in your browser...")
					}
				case "done":
					fmt.Fprintln(stderr, "[auth] Signed in.")
				}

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

	cfg := config.Load(layout.DefaultsFile())
	contextSpec := buildContextSpec(layout, cfg, "")
	inDraftDir := filepath.Clean(workDir) == filepath.Clean(layout.DraftDir())
	eval := newDirectACPEvaluator(cfg, layout, contextSpec, inDraftDir)
	runner := execx.OSRunner{}
	store := userstore.Store{Layout: layout, Runner: runner, Context: &contextSpec}
	var (
		beforeDigest userstore.TreeDigest
		beforeOK     bool
	)
	if inDraftDir {
		_ = store.SyncContext(contextSpec)
		if cfg.AutoPreviewEnabled() {
			if d, dErr := store.Digest(); dErr == nil {
				beforeDigest = d
				beforeOK = true
			}
		}
	}

	tr, err := acp.StartStdio(cfg.EffectiveAgentCommand(os.Getenv("KNIT_AGENT_CMD")), workDir, os.Stderr)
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
			if dec := eval.Evaluate(req); dec.Allow {
				return acp.SelectPermission(dec.OptionID), nil
			}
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
			var method acp.AuthMethod
			if pref := strings.TrimSpace(os.Getenv("KNIT_AGENT_AUTH_METHOD")); pref != "" {
				method = acp.AuthMethod{ID: pref, Name: pref}
				for _, m := range initRes.AuthMethods {
					if strings.EqualFold(m.ID, pref) {
						method = m
						break
					}
				}
			} else {
				methodID, cancelled := promptTerminalAuth(ctx, promptReader, safeStderr, initRes.AgentInfo.Name, initRes.AuthMethods)
				if cancelled || methodID == "" {
					return errors.New("sign-in cancelled")
				}
				method = acp.AuthMethod{ID: methodID, Name: methodID}
				for _, m := range initRes.AuthMethods {
					if strings.EqualFold(m.ID, methodID) {
						method = m
						break
					}
				}
			}
			if method.Name != "" {
				fmt.Fprintf(safeStderr, "[auth] Sign in (%s) in your browser...\n", method.Name)
			} else {
				fmt.Fprintln(safeStderr, "[auth] Sign in in your browser...")
			}
			if authErr := client.Authenticate(ctx, method.ID); authErr != nil {
				return fmt.Errorf("authenticate (%s): %w", method.ID, authErr)
			}
			fmt.Fprintln(safeStderr, "[auth] Signed in.")
			sess, err = client.NewSession(ctx, acp.NewSessionParams{CWD: workDir})
		}
	}
	if err != nil {
		return err
	}

	if mode := cfg.EffectiveSessionMode(os.Getenv("KNIT_AGENT_MODE")); mode != "" {
		if mErr := client.ApplyPreferredMode(ctx, sess, mode); mErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintf(os.Stderr, "knit: acp session/set_mode (%s): %v\n", mode, mErr)
		}
	}
	if model := cfg.EffectiveAgentModel(os.Getenv("KNIT_AGENT_MODEL")); model != "" {
		if mErr := client.ApplyPreferredModel(ctx, sess, model); mErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintf(os.Stderr, "knit: acp session/set_model (%s): %v\n", model, mErr)
		}
	}

	res, err := client.Prompt(ctx, acp.PromptParams{
		SessionID: sess.SessionID,
		Prompt:    blocks,
	})
	if err == nil && ctx.Err() == nil && beforeOK && res.StopReason != "cancelled" {
		if afterDigest, dErr := store.Digest(); dErr == nil {
			if diff := userstore.DiffDigests(beforeDigest, afterDigest); diff.Any() {
				previewOK := false
				if st, stErr := store.Status(); stErr == nil {
					if st.Previewing {
						previewOK = true
					} else if _, pErr := store.Preview(ctx); pErr == nil {
						previewOK = true
					}
				}
				if previewOK {
					reloadLiveDesktop(ctx, layout, runner, cfg, "", diff)
				}
			}
		}
	}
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
	if tc != nil && tc.Kind != "" {
		fmt.Fprintf(stderr, "\nknit: permission requested [%s] for %s\n", tc.Kind, title)
	} else {
		fmt.Fprintf(stderr, "\nknit: permission requested for %s\n", title)
	}
	if tc != nil && len(tc.Locations) > 0 {
		for _, loc := range tc.Locations {
			if loc.Path != "" {
				fmt.Fprintf(stderr, "  path: %s\n", loc.Path)
			}
		}
	}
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

func promptTerminalAuth(ctx context.Context, pr *linePromptReader, stderr io.Writer, agentName string, methods []acp.AuthMethod) (string, bool) {
	pr.mu.Lock()
	defer pr.mu.Unlock()

	if ctx.Err() != nil {
		return "", true
	}

	name := strings.TrimSpace(agentName)
	if name == "" {
		name = "knit"
	}
	fmt.Fprintf(stderr, "\nknit: sign-in required for %s\n", name)
	for i, m := range methods {
		if m.Description != "" {
			fmt.Fprintf(stderr, "  [%d] %s — %s\n", i+1, m.Name, m.Description)
		} else {
			fmt.Fprintf(stderr, "  [%d] %s (%s)\n", i+1, m.Name, m.ID)
		}
	}
	fmt.Fprintf(stderr, "Choose sign-in option number (or Enter to cancel): ")

	line, err := pr.readLine(ctx)
	if err != nil {
		return "", true
	}
	choice := strings.TrimSpace(line)
	if choice == "" {
		return "", true
	}
	idx, err := strconv.Atoi(choice)
	if err == nil && idx >= 1 && idx <= len(methods) {
		return methods[idx-1].ID, false
	}
	return "", true
}

func runUser(ctx context.Context, layout paths.Layout, runner execx.Runner, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: knit user <init|status|preview|keep [message]|undo>")
	}
	cfg := config.Load(layout.DefaultsFile())
	contextSpec := buildContextSpec(layout, cfg, "")
	store := userstore.Store{Layout: layout, Runner: runner, Context: &contextSpec}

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
		before, bErr := store.ActiveDigest()
		wasPreviewing := false
		statusOK := false
		if cur, stErr := store.Status(); stErr == nil {
			wasPreviewing = cur.Previewing
			statusOK = true
		}
		st, err := store.Preview(ctx)
		if err != nil {
			return err
		}
		reloadUserOverlayTransition(ctx, layout, runner, cfg, store, "preview", wasPreviewing, statusOK, before, bErr)
		return printJSON(st)
	case "keep":
		before, bErr := store.ActiveDigest()
		msg := strings.Join(args[1:], " ")
		id, err := store.Keep(ctx, msg)
		if err != nil {
			return err
		}
		reloadUserOverlayTransition(ctx, layout, runner, cfg, store, "keep", false, true, before, bErr)
		fmt.Println(id)
		return nil
	case "undo":
		before, bErr := store.ActiveDigest()
		id, err := store.Undo(ctx)
		if err != nil {
			return err
		}
		reloadUserOverlayTransition(ctx, layout, runner, cfg, store, "undo", false, true, before, bErr)
		fmt.Println(id)
		return nil
	default:
		return fmt.Errorf("unknown user subcommand %q", args[0])
	}
}

func reloadUserOverlayTransition(ctx context.Context, layout paths.Layout, runner execx.Runner, cfg config.Config, store userstore.Store, action string, wasPreviewing bool, statusOK bool, before userstore.TreeDigest, beforeErr error) {
	if beforeErr == nil && (action != "preview" || statusOK) {
		if after, afterErr := store.ActiveDigest(); afterErr == nil {
			base := before
			canDiff := true
			if action == "preview" && wasPreviewing {
				if snap, sErr := store.LatestSnapshotDigest(); sErr == nil {
					base = snap
				} else {
					canDiff = false
				}
			}
			if canDiff {
				diff := userstore.DiffDigests(base, after)
				// Every CLI overlay transition updates overlay-status.json, so always
				// refresh shell overlay metadata without forcing widget or full QML reloads.
				diff.Prefs = true
				reloadLiveDesktop(ctx, layout, runner, cfg, "", diff)
				return
			}
		}
	}
	reloadLiveDesktop(ctx, layout, runner, cfg, "", userstore.FullReloadChanges())
}

func newDirectACPEvaluator(cfg config.Config, layout paths.Layout, contextSpec userstore.ContextSpec, inDraftDir bool) *policy.Evaluator {
	mode := cfg.Agent.ApprovalPolicy
	if !inDraftDir {
		mode = config.PolicyAsk
	}
	return policy.NewEvaluator(policy.Config{
		Mode:      mode,
		DraftDir:  layout.DraftDir(),
		FlakePath: contextSpec.FlakePath,
		ShellDir:  contextSpec.ShellDir,
	})
}

func buildContextSpec(layout paths.Layout, cfg config.Config, shellDir string) userstore.ContextSpec {
	homeDir, _ := os.UserHomeDir()
	resolvedShell := ""
	if cfg.Shell != config.ShellNone {
		resolvedShell = shellDir
		if resolvedShell == "" {
			resolvedShell = os.Getenv("QUICKSHELL_CONFIG")
		}
		if resolvedShell == "" && layout.ConfigDir != "" {
			candidate := filepath.Join(filepath.Dir(layout.ConfigDir), "quickshell")
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				resolvedShell = candidate
			}
		}
	}
	return userstore.ContextSpec{
		Compositor: cfg.Compositor,
		Shell:      cfg.Shell,
		FlakePath:  cfg.EffectiveFlakePath(homeDir, nil),
		ShellDir:   resolvedShell,
		DraftDir:   layout.DraftDir(),
	}
}

func detectActiveUserService() string {
	for _, svc := range []string{"knit.service", "quickshell.service"} {
		if exec.Command("systemctl", "--user", "is-active", "--quiet", svc).Run() == nil {
			return svc
		}
	}
	return ""
}

func reloadLiveDesktop(ctx context.Context, layout paths.Layout, runner execx.Runner, cfg config.Config, shellDir string, changes userstore.OverlayChanges) {
	if cfg.Shell != config.ShellNone {
		cfgEnv := shellDir
		if cfgEnv == "" {
			cfgEnv = os.Getenv("QUICKSHELL_CONFIG")
		}
		insp := inspect.Inspector{
			Runner:      runner,
			Compositor:  cfg.Compositor,
			Shell:       cfg.Shell,
			DevPathFile: layout.DevPathFile(),
			ConfigEnv:   cfgEnv,
		}
		switch {
		case changes.Overrides || changes.Other:
			_, _ = insp.IPC(ctx, "reload")
		case changes.Widgets:
			_, _ = insp.IPC(ctx, "reloadWidgets")
		case changes.Prefs:
			_, _ = insp.IPC(ctx, "reloadOverlay")
		}
	}
	if cfg.Compositor != config.CompositorNone && changes.Compositor {
		reloadHyprland(ctx, runner)
	}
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

func runLogs(layout paths.Layout, args []string) error {
	store := transcript.NewStore(transcript.Config{
		Dir: layout.TranscriptsDir(),
	})
	return runLogsIO(store, args, os.Stdout)
}

func runLogsIO(store *transcript.Store, args []string, stdout io.Writer) error {
	var (
		listMode        bool
		jsonMode        bool
		includeThoughts bool
		tailCount       int
		selector        string
	)
	parsingFlags := true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if parsingFlags {
			switch {
			case arg == "--":
				parsingFlags = false
				continue
			case arg == "-h" || arg == "--help":
				fmt.Fprintln(stdout, "usage: knit logs [--list] [--json] [--thoughts] [--tail N] [session-id]")
				return nil
			case arg == "--list":
				listMode = true
				continue
			case arg == "--json":
				jsonMode = true
				continue
			case arg == "--thoughts":
				includeThoughts = true
				continue
			case arg == "--tail":
				if i+1 >= len(args) {
					return errors.New("--tail requires a positive integer")
				}
				i++
				n, err := strconv.Atoi(args[i])
				if err != nil || n <= 0 {
					return fmt.Errorf("invalid --tail value %q: expected positive integer", args[i])
				}
				tailCount = n
				continue
			case strings.HasPrefix(arg, "--tail="):
				raw := strings.TrimPrefix(arg, "--tail=")
				n, err := strconv.Atoi(raw)
				if err != nil || n <= 0 {
					return fmt.Errorf("invalid --tail value %q: expected positive integer", raw)
				}
				tailCount = n
				continue
			case strings.HasPrefix(arg, "-"):
				return fmt.Errorf("unknown logs flag %q", arg)
			}
		}
		if selector != "" {
			return fmt.Errorf("unexpected extra logs argument %q", arg)
		}
		selector = arg
	}

	if listMode {
		if selector != "" {
			return fmt.Errorf("unexpected session argument %q with --list", selector)
		}
		summaries, err := store.List()
		if err != nil {
			return err
		}
		if jsonMode {
			if summaries == nil {
				summaries = []transcript.SessionSummary{}
			}
			raw, err := json.Marshal(summaries)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(stdout, string(raw))
			return err
		}
		if len(summaries) == 0 {
			fmt.Fprintln(stdout, "No transcripts found.")
			return nil
		}
		for _, s := range summaries {
			fmt.Fprintf(stdout, "%s  %s  %d prompts  %s\n",
				s.SessionID,
				s.UpdatedAt.Local().Format("2006-01-02 15:04:05"),
				s.PromptCount,
				formatBytes(s.SizeBytes),
			)
		}
		return nil
	}

	target := selector
	if target == "" {
		target = "latest"
	}
	entries, err := store.ReadSession(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && selector == "" {
			fmt.Fprintln(stdout, "No transcripts found.")
			return nil
		}
		return err
	}
	if tailCount > 0 && len(entries) > tailCount {
		entries = entries[len(entries)-tailCount:]
	}
	if jsonMode {
		for _, e := range entries {
			raw, mErr := json.Marshal(e)
			if mErr != nil {
				return mErr
			}
			if _, wErr := fmt.Fprintln(stdout, string(raw)); wErr != nil {
				return wErr
			}
		}
		return nil
	}
	_, err = io.WriteString(stdout, transcript.FormatHuman(entries, includeThoughts))
	return err
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func printUsage() {
	fmt.Print(`knit — runtime CLI for the knit NixOS desktop

Usage:
  knit inspect state
  knit inspect ipc <method> [args...]
  knit inspect shot [output.png] [--bar | --region "X,Y WxH"]
  knit theme [--os-only] <light|dark> [wallpaper-path]
  knit dev [shell-dir]
  knit run [shell-dir]
  knit ask [--image <path>]... <prompt>
  knit logs [--list] [--json] [--thoughts] [--tail N] [session-id]
  knit user <init|status|preview|keep [message]|undo>
  knit version
`)
}
