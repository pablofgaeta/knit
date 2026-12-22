<div align="center">
  <h1>
    <img src="assets/icons/knit.png" alt="knit icon" width="96" />
    <br />
    knit
  </h1>
  <p>A NixOS desktop that's easy to customize without being easy to break.</p>
</div>

Most desktops force a choice: stay locked into rigid defaults so updates don't break things, or tweak everything by hand and risk breaking your setup. `knit` separates the underlying system from your personal layer so you can reshape how your desktop looks and behaves in real time, preview changes safely, and roll back whenever you want.

You can shape it whichever way fits you best:

- **Describe what you want:** ask the built-in assistant to change colors, add a widget, or rearrange a panel, preview it live, and keep or undo it in one click.
- **Edit directly:** tweak themes, widgets, and compositor rules in your editor with instant hot-reload and full version history.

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
- `knit theme <light|dark> [wallpaper]` syncs the desktop portal color scheme, wallpaper, and window borders.
- `knit user init | status | preview | keep [message] | undo` manages the personal draft, live preview, and atomic active snapshots.
- `knit inspect state | ipc <method> | shot [output.png] [--bar | --region]` inspects live desktop state and captures screenshots.

## Docs

- [Architecture](docs/architecture.md)
- [Engineering & Design Guide](AGENTS.md)
