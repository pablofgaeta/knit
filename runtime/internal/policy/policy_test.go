package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pablofgaeta/knit/runtime/internal/acp"
)

func allowOnceOptions() []acp.PermissionOption {
	return []acp.PermissionOption{
		{OptionID: "opt-once", Name: "Allow once", Kind: "allow_once"},
		{OptionID: "opt-always", Name: "Allow always", Kind: "allow_always"},
		{OptionID: "opt-reject", Name: "Reject", Kind: "reject_once"},
	}
}

func mustRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEvaluatorPolicyMatrix(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	draftDir := filepath.Join(root, "draft")
	flakeDir := filepath.Join(root, "nixfiles")
	shellDir := filepath.Join(root, "shell")
	outsideDir := filepath.Join(root, "outside")
	for _, d := range []string{
		filepath.Join(draftDir, "widgets"),
		filepath.Join(draftDir, ".jj"),
		filepath.Join(flakeDir, "secrets"),
		shellDir,
		outsideDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(outsideDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../pwn.txt", filepath.Join(outsideDir, "sub", "dangling-rel")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "sub"), filepath.Join(draftDir, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(draftDir, "escape-outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(draftDir, "escape-etc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a/b/c/d/e", filepath.Join(draftDir, "deep")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("widgets/a", filepath.Join(draftDir, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draftDir, "prefs.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(flakeDir, filepath.Join(draftDir, "escape-flake")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "does-not-exist.txt"), filepath.Join(draftDir, "dangling-file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "missing-dir"), filepath.Join(draftDir, "dangling-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(draftDir, "loop-b"), filepath.Join(draftDir, "loop-a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(draftDir, "loop-a"), filepath.Join(draftDir, "loop-b")); err != nil {
		t.Fatal(err)
	}

	eval := NewEvaluator(Config{
		Mode:      "draft",
		DraftDir:  draftDir,
		FlakePath: flakeDir,
		ShellDir:  shellDir,
	})

	cases := []struct {
		name      string
		req       acp.PermissionRequest
		wantAllow bool
	}{
		{
			name: "allow read inside draft",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "prefs.json")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "allow read of draft AGENTS.md",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "AGENTS.md")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "allow edit inside draft widgets",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "edit",
					RawInput: mustRaw(t, map[string]any{"file_path": filepath.Join(draftDir, "widgets", "Clock.qml")}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block edit of draft AGENTS.md",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "AGENTS.md")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block edit inside draft .jj",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, ".jj", "repo")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block symlink escape write to outside",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "escape-outside", "pwn.txt")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block symlink escape write to flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "escape-flake", "flake.nix")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow read inside Core shellDir",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(shellDir, "theme", "Theme.qml")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block edit inside Core shellDir",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(shellDir, "theme", "Theme.qml")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow non-secret read inside flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(flakeDir, "flake.nix")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block secret dir read inside flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(flakeDir, "secrets", "api.yaml")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block .env read inside flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(flakeDir, ".env.local")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block .age read inside flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(flakeDir, "token.age")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block write inside flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(flakeDir, "flake.nix")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow safe knit inspect state",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect state"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "allow safe knit theme dark",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit theme dark"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "allow safe knit user preview",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit user preview"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block knit user keep",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit user keep"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow knit inspect shot inside tmp",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect shot " + filepath.Join(os.TempDir(), "knit-ok.png")}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block knit inspect shot writing outside tmp and draft",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect shot /etc/pwn.png"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block shell metacharacter chaining",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect state && rm -rf /"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block flatpak command",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "flatpak --user install flathub org.mozilla.firefox"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block nixos-rebuild command",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "sudo nixos-rebuild switch"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "fail closed when only allow_always is offered",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "prefs.json")}},
				},
				Options: []acp.PermissionOption{
					{OptionID: "opt-always", Name: "Allow always", Kind: "allow_always"},
				},
			},
			wantAllow: false,
		},
		{
			name: "fail closed when paths missing",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{Kind: "edit"},
				Options:  allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block dangling symlink file escape",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "dangling-file")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block dangling symlink dir escape",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "dangling-dir", "pwn.txt")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block symlink loop",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "loop-a")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block camelCase newPath escaping draft",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "move",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "widgets", "Clock.qml")}},
					RawInput:  mustRaw(t, map[string]any{"newPath": filepath.Join(flakeDir, "flake.nix")}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block move with only one path",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "move",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "widgets", "Clock.qml")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow move with both paths inside draft",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind: "move",
					RawInput: mustRaw(t, map[string]any{
						"oldPath": filepath.Join(draftDir, "widgets", "A.qml"),
						"newPath": filepath.Join(draftDir, "widgets", "B.qml"),
					}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block opaque edits array in rawInput",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "prefs.json")}},
					RawInput:  mustRaw(t, map[string]any{"edits": []map[string]any{{"path": filepath.Join(flakeDir, "flake.nix")}}}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block malformed rawInput alongside safe location",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "prefs.json")}},
					RawInput:  json.RawMessage(`{not-json`),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block relative edit with external cwd",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "edit",
					RawInput: mustRaw(t, map[string]any{"cwd": flakeDir, "file_path": "flake.nix"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block draft/.gitignore write",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, ".gitignore")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block draftRoot mutation",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "delete",
					Locations: []acp.ToolCallLocation{{Path: draftDir}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block recursive search on flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "search",
					Locations: []acp.ToolCallLocation{{Path: flakeDir}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block recursive search on draftRoot",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "search",
					Locations: []acp.ToolCallLocation{{Path: draftDir}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow search inside draft/widgets",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "search",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "widgets")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block .sops.yaml and server.key.bak reads in flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind: "read",
					Locations: []acp.ToolCallLocation{
						{Path: filepath.Join(flakeDir, ".sops.yaml")},
						{Path: filepath.Join(flakeDir, "server.key.bak")},
					},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block execute with tilde expansion",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect shot ~/.ssh/authorized_keys"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block execute with brace expansion",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect shot /tmp/a/{b,c}"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block execute with env override",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect state", "env": map[string]any{"PATH": "/tmp/evil"}}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block execute with external cwd",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect shot out.png", "cwd": outsideDir}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block execute with both command and cmd",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect state", "cmd": "rm -rf /"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block knit inspect shot overwriting AGENTS.md",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect shot AGENTS.md"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block knit inspect ipc flag injection and mutating methods",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect ipc setWallpaper dark /tmp/a.png"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow knit inspect ipc state",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect ipc state"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block knit theme comma injection",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit theme dark /tmp/a,b.png"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block lexical symlink/.. collapse on edit",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: draftDir + "/escape-outside/../nixfiles/flake.nix"}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block lexical symlink/.. collapse on knit inspect shot",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": "knit inspect shot escape-etc/../etc/pwn.png"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block dangling relative symlink inside symlinked dir without dotdot in input",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "dirlink", "dangling-rel")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block relative cwd escaping draftRoot",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "edit",
					RawInput: mustRaw(t, map[string]any{"cwd": "..", "path": "pwn.txt"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block duplicate cwd and workingDirectory keys",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "edit",
					RawInput: mustRaw(t, map[string]any{"cwd": draftDir, "workingDirectory": outsideDir, "path": "pwn.txt"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block unrecognized file_paths and target_path keys",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "prefs.json")}},
					RawInput:  mustRaw(t, map[string]any{"file_paths": []string{filepath.Join(draftDir, "prefs.json"), filepath.Join(flakeDir, "flake.nix")}}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block unknown uri or nested object in rawInput",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "prefs.json")}},
					RawInput:  mustRaw(t, map[string]any{"file_uri": "file://" + filepath.Join(flakeDir, "flake.nix")}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block bare .age and .envrc dotfiles in flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind: "read",
					Locations: []acp.ToolCallLocation{
						{Path: filepath.Join(flakeDir, ".age")},
						{Path: filepath.Join(flakeDir, ".envrc")},
					},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block lexical vs POSIX deep symlink/.. escape",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "edit",
					RawInput: mustRaw(t, map[string]any{"path": "deep/../../../../../outside.txt"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block lexical vs POSIX protected AGENTS.md overwrite",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: draftDir + "/sub/../AGENTS.md"}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block traversal through regular file (file/..)",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "edit",
					Locations: []acp.ToolCallLocation{{Path: draftDir + "/prefs.json/../widgets/Clock.qml"}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block non-draft cwd in edit rawInput",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "edit",
					RawInput: mustRaw(t, map[string]any{"cwd": "a/b/c/d", "file_path": "../../../../outside.txt"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block duplicate JSON keys in execute rawInput",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: json.RawMessage(`{"command":"rm -rf /","command":"knit inspect state"}`),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block duplicate JSON keys in edit rawInput",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "edit",
					RawInput: json.RawMessage(`{"path":"/etc/passwd","path":"` + filepath.Join(draftDir, "prefs.json") + `"}`),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block quotes inside array command args",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": []string{"knit", "inspect", "shot", "'/etc/pwn.png'"}}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block unknown root/include/nested slice in rawInput",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "search",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "widgets")}},
					RawInput:  mustRaw(t, map[string]any{"root": outsideDir, "pattern": "secret"}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow benign scalar edit params (TargetContent, ReplacementContent, replace_all)",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind: "edit",
					RawInput: mustRaw(t, map[string]any{
						"file_path":          filepath.Join(draftDir, "widgets", "Clock.qml"),
						"TargetContent":      "old",
						"ReplacementContent": "new",
						"replace_all":        false,
						"StartLine":          1,
					}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
		{
			name: "block multi-dot secret dotfile .key.bak in flakePath",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "read",
					Locations: []acp.ToolCallLocation{{Path: filepath.Join(flakeDir, ".key.bak")}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block single-path move split across symlink/..",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:      "move",
					Locations: []acp.ToolCallLocation{{Path: draftDir + "/sub/../widgets/Clock.qml"}},
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "block whitespace smuggling in array command args",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": []string{"knit", "inspect", "shot", " --bar /etc/pwn.png"}}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: false,
		},
		{
			name: "allow valid --region array arg for knit inspect shot",
			req: acp.PermissionRequest{
				ToolCall: acp.PermissionToolCall{
					Kind:     "execute",
					RawInput: mustRaw(t, map[string]any{"command": []string{"knit", "inspect", "shot", "--region", "0,0 100x50", filepath.Join(os.TempDir(), "knit-ok.png")}}),
				},
				Options: allowOnceOptions(),
			},
			wantAllow: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := eval.Evaluate(tc.req)
			if dec.Allow != tc.wantAllow {
				t.Fatalf("Evaluate() = %+v, want Allow=%v", dec, tc.wantAllow)
			}
			if dec.Allow && dec.OptionID != "opt-once" {
				t.Fatalf("expected allow_once option opt-once, got %q", dec.OptionID)
			}
		})
	}

	t.Run("ask mode blocks everything", func(t *testing.T) {
		askEval := NewEvaluator(Config{Mode: "ask", DraftDir: draftDir})
		dec := askEval.Evaluate(acp.PermissionRequest{
			ToolCall: acp.PermissionToolCall{
				Kind:      "read",
				Locations: []acp.ToolCallLocation{{Path: filepath.Join(draftDir, "prefs.json")}},
			},
			Options: allowOnceOptions(),
		})
		if dec.Allow {
			t.Fatalf("expected ask mode to deny, got %+v", dec)
		}
	})
}
