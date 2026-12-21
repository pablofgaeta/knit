# Architecture

Most Linux setups force a trade-off between system stability and fast, live customization. Pure Nix configs are reproducible but slow to iterate on for visual work; mutable dotfiles hot-reload quickly but drift, break on updates, and are hard to recover when something goes wrong.

`knit` keeps the two separate so direct editing (Nix, Lua, QML) and assistant-driven customization share the same clean foundation.

## System vs. User Layers

| Layer           | What lives here                                                                                   | Managed by                                   | Recovery                          |
| :-------------- | :------------------------------------------------------------------------------------------------ | :------------------------------------------- | :-------------------------------- |
| Core OS & shell | Nix flake, compositor, Quickshell, fonts, portals, default `.qml` and `.lua`                      | NixOS & Home Manager                         | NixOS boot generations            |
| User overlay    | `prefs.json`, `themes/`, `widgets/*.qml`, `overrides/*.qml`, `hypr.lua` in `~/.local/share/knit/` | Plain files + `jj` + atomic `active` symlink | `knit user undo` + crash watchdog |
| Apps & hardware | Flatpaks, `apps.json`, hardware/service Nix modules                                               | Flatpak or NixOS                             | NixOS generations                 |

Keeping `.qml` and `.lua` as native source files (rather than generating them from Nix expressions) gives you normal editor and LSP tooling and lets Quickshell and Hyprland hot-reload edits in under a second.

## Keeping Core Updates Safe

Customizations layer on top of Core instead of forking it, so Core updates apply cleanly across machines without merge conflicts. Any desktop surface (bars, docks, drawers, launchers, notifications, OSDs, lockscreens, or standalone widgets) composes through three boundaries:

1. **Preferences and themes (`prefs.json`, `themes/`):** versioned JSON (`schemaVersion: 1`) for OS light/dark polarity, wallpapers, theme tokens, and widget placement.
2. **User widgets (`widgets/*.qml`):** standalone QML components built against Core's `Theme`, shared primitives, and `Services`. Each widget mounts inside an error-isolated `Loader` so a broken widget cannot take down the shell.
3. **Surface overrides (`overrides/*.qml` and `hypr.lua`):** direct replacements or additions for any Core surface or compositor rule, without modifying Core files.

## Draft and Keep Workflow

Whether you edit `~/.local/share/knit/draft/` in your editor or ask an ACP-backed assistant to make changes for you, the lifecycle is identical:

```text
Edit ~/.local/share/knit/draft/ (by hand or via assistant)
  -> Preview live with hot-reload (watched for crashes)
  -> Keep: `knit user keep` snapshots in jj and atomically swaps `active`
  -> Undo: `knit user undo` (or crash watchdog) restores the previous `active` snapshot
```
