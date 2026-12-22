# knit Engineering & Design Guide

## Architecture Rules

- **Core vs. User separation**: `shell/` is immutable Core QML packaged by Nix. User customizations live in `${XDG_DATA_HOME:-$HOME/.local/share}/knit/` (`draft/`, `snapshots/`, and an atomic `active` symlink). Core MUST never be mutated by user-facing agent runs.
- **Stable Shell API**: User widgets (`widgets/*.qml`) and surface overrides (`overrides/*.qml`) depend ONLY on `Theme`, shared primitives (`Surface`, `Divider`, etc.), and `Services.*`. Mount user-authored QML inside error-isolated `Loader` boundaries so a broken customization cannot take down the rest of the desktop session.
- **Compositor isolation**: Keep compositor-specific logic confined to `shell/services/Compositor.qml` and `runtime/internal/{inspect,theme}`.
- **Protocol neutrality**: `knit` communicates with coding agents over **ACP** (Agent Client Protocol, JSON-RPC 2.0 over stdio), defaulting to `agy acp` with zero vendor lock-in.

## Visual Language

- **Editorial minimalism**: rely on typography (`Inter`, `IBM Plex Serif`, `JetBrainsMono Nerd Font`), generous spacing, and crisp `1px` hairlines.
- **Progressive disclosure**: keep primary surfaces whisper-quiet; place rich controls, overviews, and settings behind secondary triggers.
- **Themes over rigid flags**: Core owns universal OS polarity (`light` | `dark`) so portals, apps, wallpapers, and compositor stay in sync. Visual materials and layouts belong to themes and user surface customizations rather than hardcoded Core mode switches. Consume tokens from `Theme` instead of hardcoding colors or spacing.

## Go & Nix Conventions

- Prefer Go stdlib and explicit interfaces for external process/filesystem side effects.
- Write focused AAA unit/integration tests for every package under `runtime/internal/`.
- Keep `.qml` and `.lua` as native source files rather than Nix attribute sets: they are Quickshell's and Hyprland's native dynamic config languages, enabling instant hot-reloading and live agent iteration without Nix rebuilds.
- Run `(cd runtime && go test ./...)`, `nix fmt`, and `nix flake check` before completing changes.

## Review Gate

- Before finishing a feature slice or pushing a PR bookmark, run independent fresh-context read-only review subagent(s) over the changed files (`jj diff`), checking:
  - Correctness, concurrency, and failure/recovery paths (`go test -race ./...`, socket/symlink safety, QML focus and reactivity).
  - Architecture invariants above (Core vs. User separation, compositor isolation, protocol neutrality, `Theme`-only tokens).
  - Test coverage for new failure modes.
- Fix all P1/P2 findings before pushing and summarize any remaining P3 items in the final report.
