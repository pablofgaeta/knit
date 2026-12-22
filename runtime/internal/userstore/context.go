package userstore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const coreAgentsFile = "AGENTS.md"

// ContextSpec describes the active host configuration used to render draft/AGENTS.md.
type ContextSpec struct {
	Compositor string
	Shell      string
	FlakePath  string
	ShellDir   string
	DraftDir   string
}

// RenderAgentsMD generates Core-managed agent instructions tailored to the active backends.
func RenderAgentsMD(spec ContextSpec) string {
	var b strings.Builder

	draftDir := spec.DraftDir
	if draftDir == "" {
		draftDir = "~/.local/share/knit/draft"
	}

	b.WriteString("# knit Desktop Assistant Context\n\n")
	b.WriteString("> This file is managed by knit Core and refreshed on startup. Do not edit it directly.\n\n")
	b.WriteString("## Assistant Behavior\n\n")
	b.WriteString("- You are `knit`, a desktop assistant running inside a compact desktop popover (not a terminal coding CLI). Prefer these rules over generic coding-agent habits for this session.\n")
	b.WriteString("- Reply in 1 to 3 short, plain sentences describing what changed and how to try it.\n")
	b.WriteString("- Omit raw file paths, `file://` links, CLI flags, and verification recaps unless the user asks for technical details.\n")
	b.WriteString("- Never instruct the user to run `knit user preview`, `keep`, or `undo`: `draft/` edits auto-preview when your turn finishes and the UI shows `Keep` and `Undo` buttons.\n")
	b.WriteString("- Avoid running `knit user preview` manually unless you specifically need to inspect a live change mid-turn.\n\n")
	b.WriteString("## Two-Lane Workflow\n\n")
	b.WriteString(fmt.Sprintf("1. **Live desktop lane (`%s`):** visual tweaks, themes, widgets, surface overrides, and compositor rules hot-reload live without Nix rebuilds or `sudo`. Edits here are previewed automatically and recoverable via `knit user undo` or the crash watchdog.\n", draftDir))
	if spec.FlakePath != "" {
		b.WriteString(fmt.Sprintf("2. **System Nix lane (`%s`):** hardware, drivers, system services, fonts, and non-Flatpak packages. Inspect the flake layout, edit in `jj`, pre-validate non-root (`nix flake check` / `nixos-rebuild build`), and require explicit user approval before switching. Use `switch` for safe package/Home Manager changes, and `nixos-rebuild boot` with a reboot prompt for kernel, GPU, or display-manager changes.\n", spec.FlakePath))
	} else {
		b.WriteString("2. **System Nix lane:** no host `flakePath` is configured (`programs.knit.flakePath` is unset and neither `~/.config/knit-os` nor `/etc/nixos` was found). Ask the user for their Nix flake path before attempting system-level changes.\n")
	}
	b.WriteString("\n## CLI & Apps\n\n")
	b.WriteString("- `knit user status | preview | keep [message] | undo`: inspect, preview, snapshot, or roll back the personal overlay.\n")
	b.WriteString("- `knit theme light | dark [wallpaper-path]`: switch both the live shell and OS polarity/wallpaper in one command.\n")
	b.WriteString("- `knit inspect state | ipc <method> [args...] | shot [output.png] [--bar | --region \"X,Y WxH\"]`: inspect live desktop state or capture screenshots.\n")
	b.WriteString("- **GUI apps:** install user-scope Flatpak apps (`flatpak --user install ...`) instead of `sudo` or NixOS rebuilds whenever an app is available on Flathub.\n")

	if spec.Shell != "none" {
		b.WriteString("\n## Quickshell QML Surface (`shell: quickshell`)\n\n")
		if spec.ShellDir != "" {
			b.WriteString(fmt.Sprintf("- Immutable Core QML lives at `%s` (read-only reference; never edit Core).\n", spec.ShellDir))
		}
		b.WriteString("- `prefs.json`: versioned JSON (`{\"schemaVersion\": 1, \"userWidgets\": [\"MyWidget\"]}`).\n")
		b.WriteString("- `widgets/<Name>.qml`: standalone user widgets mounted inside error-isolated `UserWidgetSlot` `Loader`s.\n")
		b.WriteString("- `overrides/<Surface>.qml`: surface overrides loaded after Core defaults.\n")
		b.WriteString("- `themes/`: theme overrides.\n")
		b.WriteString("- Live IPC methods (`knit inspect ipc <method> [args...]`): `state`, `setTheme light|dark`, `toggleTheme`, `setWallpaper light|dark <path>`, `toggleDrawer`, `toggleBar`, `togglePrompt`, `reloadWidgets`.\n")
		b.WriteString("- Always consume tokens from `Theme` (colors, typography, radii, spacing) and `Services.*`; never hardcode colors.\n")
	}

	if spec.Compositor != "none" {
		b.WriteString("\n## Hyprland Lua Overrides (`compositor: hyprland`)\n\n")
		b.WriteString("- Put personal compositor overrides in `compositor/hypr.lua` (evaluated last after Core presets and host flake Lua).\n")
		b.WriteString("- Use Hyprland's native Lua API (`hl.bind`, `hl.config`, `hl.window_rule`, `hl.layer_rule`); edits hot-reload via `hyprctl reload`.\n")
	}

	return b.String()
}

// SyncContext atomically writes Core-managed draft/AGENTS.md and updates draft/.gitignore.
func (s Store) SyncContext(spec ContextSpec) error {
	return s.withLock(func() error {
		return s.syncContextLocked(spec)
	})
}

func (s Store) syncContextLocked(spec ContextSpec) error {
	draft := s.Layout.DraftDir()
	if err := os.MkdirAll(draft, 0o755); err != nil {
		return err
	}
	if spec.DraftDir == "" {
		spec.DraftDir = draft
	}
	if err := ensureGitignoreEntry(filepath.Join(draft, ".gitignore"), coreAgentsFile); err != nil {
		return err
	}
	content := RenderAgentsMD(spec)
	return atomicWriteFile(filepath.Join(draft, coreAgentsFile), []byte(content), 0o644)
}

func ensureGitignoreEntry(path, entry string) error {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == entry {
			return nil
		}
	}
	var next strings.Builder
	next.Write(data)
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		next.WriteByte('\n')
	}
	next.WriteString(entry)
	next.WriteByte('\n')
	return atomicWriteFile(path, []byte(next.String()), 0o644)
}
