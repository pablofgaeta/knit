<div align="center">
  <h1>
    <img src="assets/icons/knit.png" alt="knit icon" width="96" />
    <br />
    knit
  </h1>
  <p>A malleable NixOS desktop with live customization and automatic rollback.</p>
</div>

`knit` is a NixOS desktop built around a safe runtime for live customization. It works out of the box as a ready-to-use desktop, or drops cleanly into an existing NixOS flake.

To keep system stability and fast iteration from competing, `knit` splits your desktop into two layers: a reproducible NixOS base and a snapshotted UI overlay. Its core stays immutable so upstream updates apply cleanly alongside your own Nix flake. On top, your personal themes, widgets, and compositor tweaks reload instantly in place without waiting on a rebuild.

Whether you edit files directly or ask a local coding agent, both follow the same safe workflow. Overlay changes can be previewed live with a one-click keep or undo. If a broken edit crashes the shell, the watchdog rolls back to the last working snapshot automatically.

## Built With

- **System & updates:** NixOS and Home Manager
- **Desktop & shell:** Hyprland (Lua) and Quickshell (QML)
- **User snapshots & runtime:** `jj` (Jujutsu) and a small Go CLI (`knit`)
- **Assistant protocol:** ACP (Agent Client Protocol) so any compatible agent can plug in

## Development

```bash
# Run tests and flake checks
nix flake check

# Format Nix, Go, and Markdown
nix fmt

# Enter the dev shell
nix develop
```

## CLI

- `knit dev [shell-dir]` pauses the running shell service and launches hot-reloading `qs` against a local directory.
- `knit run [shell-dir]` supervises `qs` with crash-loop recovery and hosts the local ACP daemon socket.
- `knit ask [--image <path>]... <prompt>` sends a prompt (with optional image attachments) to the configured ACP agent.
- `knit logs [--list] [--json] [--thoughts] [--tail N] [session-id]` inspects persisted protocol-neutral session transcripts.
- `knit theme <light|dark> [wallpaper]` syncs the desktop portal color scheme, wallpaper, and window borders.
- `knit user init | status | preview | keep [message] | undo` manages the personal draft, live preview, and atomic active snapshots.
- `knit inspect state | ipc <method> | shot [output.png] [--bar | --region]` inspects live desktop state and captures screenshots.

## Docs

- [Architecture](docs/architecture.md)
- [Engineering & Design Guide](AGENTS.md)
