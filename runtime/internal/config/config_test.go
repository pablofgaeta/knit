package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadDefaultsWhenMissingOrCorrupt(t *testing.T) {
	t.Parallel()

	t.Run("missing file returns defaults", func(t *testing.T) {
		cfg := Load(filepath.Join(t.TempDir(), "does-not-exist.json"))
		if cfg.Compositor != CompositorHyprland {
			t.Fatalf("Compositor = %q, want %q", cfg.Compositor, CompositorHyprland)
		}
		if cfg.Shell != ShellQuickshell {
			t.Fatalf("Shell = %q, want %q", cfg.Shell, ShellQuickshell)
		}
		if cfg.Agent.ApprovalPolicy != PolicyDraft {
			t.Fatalf("ApprovalPolicy = %q, want %q", cfg.Agent.ApprovalPolicy, PolicyDraft)
		}
		if !cfg.AutoPreviewEnabled() {
			t.Fatal("AutoPreviewEnabled() = false, want true")
		}
	})

	t.Run("corrupt json returns defaults", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "defaults.json")
		if err := os.WriteFile(p, []byte("{not-json"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := Load(p)
		if cfg.Compositor != CompositorHyprland || cfg.Shell != ShellQuickshell || cfg.Agent.ApprovalPolicy != PolicyDraft || !cfg.AutoPreviewEnabled() {
			t.Fatalf("unexpected defaults for corrupt json: %+v", cfg)
		}
	})

	t.Run("partial legacy json preserves wallpapers and fills defaults", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "defaults.json")
		if err := os.WriteFile(p, []byte(`{"lightWallpaper":"/a.jpg","darkWallpaper":"/b.jpg"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := Load(p)
		if cfg.LightWallpaper != "/a.jpg" || cfg.DarkWallpaper != "/b.jpg" {
			t.Fatalf("wallpapers = (%q, %q), want (/a.jpg, /b.jpg)", cfg.LightWallpaper, cfg.DarkWallpaper)
		}
		if cfg.Compositor != CompositorHyprland || cfg.Shell != ShellQuickshell || cfg.Agent.ApprovalPolicy != PolicyDraft || !cfg.AutoPreviewEnabled() {
			t.Fatalf("expected defaults for omitted fields, got %+v", cfg)
		}
	})

	t.Run("explicit none backends and autoPreview false", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "defaults.json")
		body := `{
			"compositor": "none",
			"shell": "none",
			"flakePath": "/home/u/nixfiles",
			"agent": {
				"command": ["opencode", "acp"],
				"approvalPolicy": "ask",
				"autoPreview": false
			}
		}`
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := Load(p)
		if cfg.Compositor != CompositorNone {
			t.Fatalf("Compositor = %q, want none", cfg.Compositor)
		}
		if cfg.Shell != ShellNone {
			t.Fatalf("Shell = %q, want none", cfg.Shell)
		}
		if cfg.FlakePath != "/home/u/nixfiles" {
			t.Fatalf("FlakePath = %q, want /home/u/nixfiles", cfg.FlakePath)
		}
		if cfg.Agent.ApprovalPolicy != PolicyAsk {
			t.Fatalf("ApprovalPolicy = %q, want ask", cfg.Agent.ApprovalPolicy)
		}
		if cfg.AutoPreviewEnabled() {
			t.Fatal("AutoPreviewEnabled() = true, want false")
		}
		if !reflect.DeepEqual(cfg.Agent.Command, []string{"opencode", "acp"}) {
			t.Fatalf("Agent.Command = %v, want [opencode acp]", cfg.Agent.Command)
		}
	})

	t.Run("invalid enum values normalize to defaults", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "defaults.json")
		body := `{"compositor":"bogus","shell":"bogus","agent":{"approvalPolicy":"yolo"}}`
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := Load(p)
		if cfg.Compositor != CompositorHyprland || cfg.Shell != ShellQuickshell || cfg.Agent.ApprovalPolicy != PolicyDraft {
			t.Fatalf("expected normalized defaults, got %+v", cfg)
		}
	})
}

func TestEffectiveAgentCommandPrecedence(t *testing.T) {
	t.Parallel()

	cfg := Config{Agent: AgentConfig{Command: []string{"claude", "acp"}}}

	if got := cfg.EffectiveAgentCommand("custom-agent --acp"); !reflect.DeepEqual(got, []string{"custom-agent", "--acp"}) {
		t.Fatalf("env override = %v, want [custom-agent --acp]", got)
	}
	if got := cfg.EffectiveAgentCommand(""); !reflect.DeepEqual(got, []string{"claude", "acp"}) {
		t.Fatalf("config command = %v, want [claude acp]", got)
	}
	// Mutating returned slice must not mutate config.
	got := cfg.EffectiveAgentCommand("")
	got[0] = "mutated"
	if cfg.Agent.Command[0] != "claude" {
		t.Fatal("EffectiveAgentCommand did not return defensive copy")
	}

	empty := Default()
	if got := empty.EffectiveAgentCommand(""); !reflect.DeepEqual(got, []string{"agy", "acp"}) {
		t.Fatalf("default command = %v, want [agy acp]", got)
	}
}

func TestEffectiveFlakePathPrecedence(t *testing.T) {
	t.Parallel()

	explicit := Config{FlakePath: "/custom/flake"}
	if got := explicit.EffectiveFlakePath("/home/u", func(string) bool { return true }); got != "/custom/flake" {
		t.Fatalf("explicit = %q, want /custom/flake", got)
	}

	tilde := Config{FlakePath: "~/nixfiles"}
	if got := tilde.EffectiveFlakePath("/home/u", func(string) bool { return false }); got != "/home/u/nixfiles" {
		t.Fatalf("tilde = %q, want /home/u/nixfiles", got)
	}

	empty := Default()
	if got := empty.EffectiveFlakePath("/home/u", func(p string) bool {
		return p == "/home/u/.config/knit-os" || p == "/etc/nixos"
	}); got != "/home/u/.config/knit-os" {
		t.Fatalf("knit-os fallback = %q, want /home/u/.config/knit-os", got)
	}

	if got := empty.EffectiveFlakePath("/home/u", func(p string) bool {
		return p == "/etc/nixos"
	}); got != "/etc/nixos" {
		t.Fatalf("/etc/nixos fallback = %q, want /etc/nixos", got)
	}

	if got := empty.EffectiveFlakePath("/home/u", func(string) bool { return false }); got != "" {
		t.Fatalf("none present = %q, want empty", got)
	}
}

func TestEffectiveSessionModePrecedence(t *testing.T) {
	t.Parallel()

	def := Default()
	if got := def.EffectiveSessionMode(""); got != SessionModeAuto {
		t.Fatalf("default sessionMode = %q, want %q", got, SessionModeAuto)
	}
	if got := def.EffectiveSessionMode("plan"); got != "plan" {
		t.Fatalf("env override = %q, want plan", got)
	}
	if got := def.EffectiveSessionMode("none"); got != "" {
		t.Fatalf("env none = %q, want empty", got)
	}
	if got := def.EffectiveSessionMode("off"); got != "" {
		t.Fatalf("env off = %q, want empty", got)
	}

	p := filepath.Join(t.TempDir(), "defaults.json")
	if err := os.WriteFile(p, []byte(`{"agent":{"sessionMode":""}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Load(p).EffectiveSessionMode(""); got != "" {
		t.Fatalf("explicit empty sessionMode = %q, want empty", got)
	}

	if err := os.WriteFile(p, []byte(`{"agent":{"sessionMode":"accept-edits"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Load(p).EffectiveSessionMode(""); got != "accept-edits" {
		t.Fatalf("configured sessionMode = %q, want accept-edits", got)
	}
}

func TestEffectiveAgentModelPrecedence(t *testing.T) {
	t.Parallel()

	def := Default()
	if got := def.EffectiveAgentModel(""); got != DefaultAgentModel {
		t.Fatalf("default model = %q, want %q", got, DefaultAgentModel)
	}
	if got := def.EffectiveAgentModel("gemini-4-neon-medium"); got != "gemini-4-neon-medium" {
		t.Fatalf("env override = %q, want gemini-4-neon-medium", got)
	}

	p := filepath.Join(t.TempDir(), "defaults.json")
	if err := os.WriteFile(p, []byte(`{"agent":{"model":""}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Load(p).EffectiveAgentModel(""); got != "" {
		t.Fatalf("explicit empty model = %q, want empty", got)
	}

	if err := os.WriteFile(p, []byte(`{"agent":{"model":"gemini-4-neon-medium"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Load(p)
	if got := cfg.EffectiveAgentModel(""); got != "gemini-4-neon-medium" {
		t.Fatalf("configured model = %q, want gemini-4-neon-medium", got)
	}
	for _, disable := range []string{"none", "off", "default"} {
		if got := cfg.EffectiveAgentModel(disable); got != "" {
			t.Fatalf("env %q = %q, want empty", disable, got)
		}
	}
}
