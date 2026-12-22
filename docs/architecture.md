# Architecture

Most Linux setups force a trade-off between system stability and fast, live customization. Pure Nix configs are reproducible but slow to iterate on for visual work; mutable dotfiles hot-reload quickly but drift, break on updates, and are hard to recover when something goes wrong.

`knit` keeps the two separate so direct editing (Nix, Lua, QML) and assistant-driven customization share the same clean foundation — whether you want a batteries-included desktop out of the box or a modular shell layer inside an existing NixOS flake.

## Composable Core & Backend Presets

`knit` ships immutable Core modules (`nixosModules.knit` and `homeManagerModules.knit`) that are batteries-included by default — Quickshell, the `knit` supervisor and daemon, portals, fonts, and user-scope Flatpak — using `lib.mkDefault` so any host flake can override individual pieces without option conflicts.

Both compositor and shell backends are selectable (`services.knit.compositor`, `programs.knit.compositor.backend` = `"hyprland" | "none"`, and `programs.knit.shell.backend` = `"quickshell" | "none"`). For Hyprland specifically, `programs.knit.compositor.preset` selects how much Core baseline loads before host and user overrides:

- **`"default"`** _(default)_: shell plumbing (`^shell-*$` blur rules, `SUPER + SHIFT + SPACE` prompt keybind via `programs.knit.compositor.promptBind`, and loading `~/.local/share/knit/active/compositor/hypr.lua`) plus starter Hyprland Lua defaults (keybinds, gestures, media keys, styles, and window rules) for out-of-the-box hosts.
- **`"minimal"`**: shell plumbing only — merges cleanly with custom Hyprland Lua in an existing NixOS flake without touching your personal bindings or styles.

Hyprland evaluates configuration in order: Core (`compositor.preset`) -> optional host Nix flake Lua -> `~/.local/share/knit/active/compositor/hypr.lua` last. Core updates stay conflict-free and recoverable while personal tweaks hot-reload live.

## Two-Lane User Model

On any host, user configuration is split into two lanes matched to speed and blast radius:

| Lane                  | What lives here                                                                                                                                              | Managed by                                                                   | Speed & Recovery                                                                                              |
| :-------------------- | :----------------------------------------------------------------------------------------------------------------------------------------------------------- | :--------------------------------------------------------------------------- | :------------------------------------------------------------------------------------------------------------ |
| **Live desktop lane** | `prefs.json`, `themes/`, `widgets/*.qml`, `overrides/*.qml`, `compositor/hypr.lua` in `~/.local/share/knit/`, plus user-scope Flatpak GUI apps (`apps.json`) | Plain files + `jj` + atomic `active` symlink (`flatpak --user` for GUI apps) | Sub-second hot-reload; `knit user undo` + crash watchdog                                                      |
| **System Nix lane**   | Host Nix flake (`programs.knit.flakePath`): hardware, services, printers, fonts, non-Flatpak packages, Home Manager modules                                  | NixOS & Home Manager (`jj` / Git)                                            | Pre-validated non-root (`nix flake check` / `nixos-rebuild build`), explicit approval, NixOS boot generations |

- **Live desktop lane first:** visual tweaks, shell widgets, compositor rules, and most GUI apps (via user-scope Flatpak) stay out of `sudo` and Nix rebuilds. Keeping `.qml` and `.lua` as native source files (rather than generating them from Nix expressions) preserves normal editor/LSP tooling and sub-second hot-reload.
- **System Nix lane when needed:** hardware, system services, drivers, and non-Flatpak packages remain fully editable through the host flake (`programs.knit.flakePath`, which simply points `knit` at the writable flake directory on disk — any flake layout works, defaulting to `~/.config/knit-os` or `/etc/nixos` when unset). Safe changes (packages, fonts, printing, Home Manager tweaks) can apply via `switch`; heavier changes (kernel, GPU drivers, display manager / compositor upgrades) stage via `nixos-rebuild boot` and prompt for a reboot so the active Wayland session is not disrupted mid-switch.

## Keeping Core Updates Safe

Customizations layer on top of Core instead of forking it, so Core updates apply cleanly across machines without merge conflicts. Desktop surfaces (bars, docks, drawers, launchers, notifications, OSDs, lockscreens, or standalone widgets) compose through three boundaries:

1. **Preferences and themes (`prefs.json`, `themes/`):** versioned JSON (`schemaVersion: 1`) for theme tokens and widget placement (with ephemeral polarity/wallpaper toggles in `~/.local/state/knit/state.json` and declarative defaults in `~/.config/knit/defaults.json`).
2. **User widgets (`widgets/*.qml`):** standalone QML components built against Core's `Theme`, shared primitives, and `Services`. Each widget mounts inside an error-isolated `Loader` so a broken widget cannot take down the shell.
3. **Surface overrides (`overrides/*.qml` and `compositor/hypr.lua`):** direct replacements or additions for Core surfaces and compositor rules, loaded after Core defaults without modifying Core files.

## Draft and Keep Workflow

Whether you edit `~/.local/share/knit/draft/` in your editor or ask an ACP-backed assistant to make changes for you, the live lifecycle is identical:

```text
Edit ~/.local/share/knit/draft/ (by hand or via assistant)
  -> Preview live with hot-reload (watched for crashes)
  -> Keep: `knit user keep` snapshots in jj and atomically swaps `active`
  -> Undo: `knit user undo` (or crash watchdog) restores the previous `active` snapshot
```

When starting an ACP session, `knit` requests `programs.knit.agent.sessionMode` (default `"auto"`, override via `KNIT_AGENT_MODE`) via standard ACP `session/set_mode` and `programs.knit.agent.model` (default `"gemini-helium-medium"`, override via `KNIT_AGENT_MODEL`) via `session/set_model` whenever the connected agent advertises them, while `programs.knit.agent.approvalPolicy` (`"draft"` | `"ask"`) governs any `session/request_permission` escalated to the client.
