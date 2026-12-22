package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const (
	CompositorHyprland = "hyprland"
	CompositorNone     = "none"

	ShellQuickshell = "quickshell"
	ShellNone       = "none"

	PolicyDraft = "draft"
	PolicyAsk   = "ask"

	SessionModeAuto   = "auto"
	DefaultAgentModel = "gemini-helium-medium"
)

// AgentConfig holds declarative ACP agent preferences from defaults.json.
type AgentConfig struct {
	Command        []string `json:"command,omitempty"`
	ApprovalPolicy string   `json:"approvalPolicy,omitempty"`
	SessionMode    *string  `json:"sessionMode,omitempty"`
	Model          *string  `json:"model,omitempty"`
	AutoPreview    *bool    `json:"autoPreview,omitempty"`
}

// Config holds declarative knit configuration written by Home Manager (~/.config/knit/defaults.json).
type Config struct {
	Compositor     string      `json:"compositor,omitempty"`
	Shell          string      `json:"shell,omitempty"`
	FlakePath      string      `json:"flakePath,omitempty"`
	LightWallpaper string      `json:"lightWallpaper,omitempty"`
	DarkWallpaper  string      `json:"darkWallpaper,omitempty"`
	Agent          AgentConfig `json:"agent,omitempty"`
}

func boolPtr(v bool) *bool    { return &v }
func strPtr(v string) *string { return &v }

// Default returns the default knit runtime configuration.
func Default() Config {
	return Config{
		Compositor: CompositorHyprland,
		Shell:      ShellQuickshell,
		Agent: AgentConfig{
			ApprovalPolicy: PolicyDraft,
			SessionMode:    strPtr(SessionModeAuto),
			Model:          strPtr(DefaultAgentModel),
			AutoPreview:    boolPtr(true),
		},
	}
}

// Load reads defaults.json from path, returning normalized defaults if missing or invalid.
func Load(path string) Config {
	cfg := Default()
	if path == "" {
		return cfg
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	var parsed Config
	if err := json.Unmarshal(data, &parsed); err != nil {
		return cfg
	}
	cfg.LightWallpaper = strings.TrimSpace(parsed.LightWallpaper)
	cfg.DarkWallpaper = strings.TrimSpace(parsed.DarkWallpaper)
	cfg.FlakePath = strings.TrimSpace(parsed.FlakePath)

	switch strings.ToLower(strings.TrimSpace(parsed.Compositor)) {
	case CompositorHyprland, CompositorNone:
		cfg.Compositor = strings.ToLower(strings.TrimSpace(parsed.Compositor))
	}
	switch strings.ToLower(strings.TrimSpace(parsed.Shell)) {
	case ShellQuickshell, ShellNone:
		cfg.Shell = strings.ToLower(strings.TrimSpace(parsed.Shell))
	}
	switch strings.ToLower(strings.TrimSpace(parsed.Agent.ApprovalPolicy)) {
	case PolicyDraft, PolicyAsk:
		cfg.Agent.ApprovalPolicy = strings.ToLower(strings.TrimSpace(parsed.Agent.ApprovalPolicy))
	}
	if parsed.Agent.SessionMode != nil {
		cfg.Agent.SessionMode = strPtr(strings.TrimSpace(*parsed.Agent.SessionMode))
	}
	if parsed.Agent.Model != nil {
		cfg.Agent.Model = strPtr(strings.TrimSpace(*parsed.Agent.Model))
	}
	if parsed.Agent.AutoPreview != nil {
		cfg.Agent.AutoPreview = boolPtr(*parsed.Agent.AutoPreview)
	}
	if len(parsed.Agent.Command) > 0 {
		cmd := make([]string, 0, len(parsed.Agent.Command))
		for _, arg := range parsed.Agent.Command {
			if s := strings.TrimSpace(arg); s != "" {
				cmd = append(cmd, s)
			}
		}
		if len(cmd) > 0 {
			cfg.Agent.Command = cmd
		}
	}
	return cfg
}

// AutoPreviewEnabled reports whether auto-preview after draft edits is enabled.
func (c Config) AutoPreviewEnabled() bool {
	if c.Agent.AutoPreview == nil {
		return true
	}
	return *c.Agent.AutoPreview
}

// EffectiveSessionMode resolves the preferred ACP session mode with precedence:
// envMode (KNIT_AGENT_MODE; "none"/"off" disables) -> Config.Agent.SessionMode -> "auto".
func (c Config) EffectiveSessionMode(envMode string) string {
	if raw := strings.TrimSpace(envMode); raw != "" {
		if strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") {
			return ""
		}
		return raw
	}
	if c.Agent.SessionMode == nil {
		return SessionModeAuto
	}
	return strings.TrimSpace(*c.Agent.SessionMode)
}

// EffectiveAgentModel resolves the preferred ACP session model with precedence:
// envModel (KNIT_AGENT_MODEL; "none"/"off"/"default" keeps server default) -> Config.Agent.Model -> DefaultAgentModel.
func (c Config) EffectiveAgentModel(envModel string) string {
	if raw := strings.TrimSpace(envModel); raw != "" {
		if strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") || strings.EqualFold(raw, "default") {
			return ""
		}
		return raw
	}
	if c.Agent.Model == nil {
		return DefaultAgentModel
	}
	return strings.TrimSpace(*c.Agent.Model)
}

// EffectiveAgentCommand resolves the ACP agent command with precedence:
// envCmd (KNIT_AGENT_CMD) -> Config.Agent.Command -> ["agy", "acp"].
func (c Config) EffectiveAgentCommand(envCmd string) []string {
	if raw := strings.TrimSpace(envCmd); raw != "" {
		if fields := strings.Fields(raw); len(fields) > 0 {
			return fields
		}
	}
	if len(c.Agent.Command) > 0 {
		out := make([]string, len(c.Agent.Command))
		copy(out, c.Agent.Command)
		return out
	}
	return []string{"agy", "acp"}
}

// EffectiveFlakePath returns the configured FlakePath or falls back to
// ~/.config/knit-os or /etc/nixos if present.
func (c Config) EffectiveFlakePath(homeDir string, exists func(string) bool) string {
	if c.FlakePath != "" {
		if homeDir != "" {
			if c.FlakePath == "~" {
				return homeDir
			}
			if strings.HasPrefix(c.FlakePath, "~/") {
				return filepath.Join(homeDir, strings.TrimPrefix(c.FlakePath, "~/"))
			}
		}
		return c.FlakePath
	}
	if exists == nil {
		exists = dirExists
	}
	if homeDir != "" {
		candidate := filepath.Join(homeDir, ".config", "knit-os")
		if exists(candidate) {
			return candidate
		}
	}
	if exists("/etc/nixos") {
		return "/etc/nixos"
	}
	return ""
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
