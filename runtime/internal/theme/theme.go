package theme

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/pablofgaeta/knit/runtime/internal/config"
	"github.com/pablofgaeta/knit/runtime/internal/execx"
)

// Scheme represents the OS polarity.
type Scheme string

const (
	Light Scheme = "light"
	Dark  Scheme = "dark"
)

// Defaults holds declarative theme defaults written by Home Manager (~/.config/knit/defaults.json).
type Defaults struct {
	LightWallpaper string `json:"lightWallpaper"`
	DarkWallpaper  string `json:"darkWallpaper"`
}

// LoadDefaults reads theme defaults from path, returning zero Defaults if missing or invalid.
func LoadDefaults(path string) Defaults {
	cfg := config.Load(path)
	return Defaults{
		LightWallpaper: cfg.LightWallpaper,
		DarkWallpaper:  cfg.DarkWallpaper,
	}
}

// Applier synchronizes portal color-scheme, wallpaper, and compositor borders.
type Applier struct {
	Runner         execx.Runner
	FileExists     func(string) bool
	Compositor     string
	LightWallpaper string
	DarkWallpaper  string
}

// Apply transitions OS-level theme targets to the requested scheme.
func (a Applier) Apply(ctx context.Context, scheme Scheme, wallpaperOverride string) error {
	var dconfScheme, hyprEval, wallpaper string

	switch scheme {
	case Light:
		dconfScheme = "'prefer-light'"
		wallpaper = a.LightWallpaper
		hyprEval = `hl.config({ general = { col = { active_border = "rgba(3d475499)", inactive_border = "rgba(626e7d33)" } }, decoration = { active_opacity = 0.92, inactive_opacity = 0.84 } })`
	case Dark:
		dconfScheme = "'prefer-dark'"
		wallpaper = a.DarkWallpaper
		hyprEval = `hl.config({ general = { col = { active_border = "rgba(aeb7c288)", inactive_border = "rgba(7a859433)" } }, decoration = { active_opacity = 0.88, inactive_opacity = 0.78 } })`
	default:
		return fmt.Errorf("invalid theme scheme %q: expected light or dark", scheme)
	}

	if wallpaperOverride != "" {
		wallpaper = wallpaperOverride
	}

	if _, err := a.Runner.LookPath("dconf"); err == nil {
		_, _ = a.Runner.Run(ctx, "dconf", "write", "/org/gnome/desktop/interface/color-scheme", dconfScheme)
	}

	if a.Compositor == config.CompositorNone {
		return nil
	}

	if _, err := a.Runner.LookPath("hyprctl"); err != nil {
		return nil
	}

	fileExists := a.FileExists
	if fileExists == nil {
		fileExists = defaultFileExists
	}

	if wallpaper != "" && fileExists(wallpaper) {
		for _, mon := range a.monitors(ctx) {
			_, _ = a.Runner.Run(ctx, "hyprctl", "hyprpaper", "wallpaper", fmt.Sprintf("%s,%s,cover", mon, wallpaper))
		}
	}

	_, _ = a.Runner.Run(ctx, "hyprctl", "eval", hyprEval)
	return nil
}

func (a Applier) monitors(ctx context.Context) []string {
	out, err := a.Runner.Run(ctx, "hyprctl", "monitors", "-j")
	if err != nil {
		return nil
	}
	var mons []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(out, &mons); err != nil {
		return nil
	}
	names := make([]string, 0, len(mons))
	for _, m := range mons {
		if m.Name != "" {
			names = append(names, m.Name)
		}
	}
	return names
}

func defaultFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
