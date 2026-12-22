package theme

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recordedRunner struct {
	calls    []string
	monitors string
}

func (r *recordedRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	cmd := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, cmd)
	if name == "hyprctl" && len(args) == 2 && args[0] == "monitors" {
		return []byte(r.monitors), nil
	}
	return []byte("ok"), nil
}

func (r *recordedRunner) LookPath(name string) (string, error) {
	return "/usr/bin/" + name, nil
}

func TestApplyLightUpdatesPortalWallpaperAndBorders(t *testing.T) {
	runner := &recordedRunner{
		monitors: `[{"name":"DP-3"},{"name":"HDMI-A-1"}]`,
	}
	applier := Applier{
		Runner:         runner,
		FileExists:     func(p string) bool { return p == "/wallpapers/day.jpg" },
		LightWallpaper: "/wallpapers/day.jpg",
		DarkWallpaper:  "/wallpapers/night.jpg",
	}

	if err := applier.Apply(context.Background(), Light, ""); err != nil {
		t.Fatalf("apply light failed: %v", err)
	}

	joined := strings.Join(runner.calls, "\n")
	for _, want := range []string{
		"dconf write /org/gnome/desktop/interface/color-scheme 'prefer-light'",
		"hyprctl hyprpaper wallpaper DP-3,/wallpapers/day.jpg,cover",
		"hyprctl hyprpaper wallpaper HDMI-A-1,/wallpapers/day.jpg,cover",
		`active_border = "rgba(3d475499)"`,
		`inactive_border = "rgba(626e7d33)"`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected command %q in:\n%s", want, joined)
		}
	}
}

func TestApplyDarkUpdatesPortalWallpaperAndBorders(t *testing.T) {
	runner := &recordedRunner{
		monitors: `[{"name":"DP-3"}]`,
	}
	applier := Applier{
		Runner:         runner,
		FileExists:     func(p string) bool { return p == "/wallpapers/night.jpg" },
		LightWallpaper: "/wallpapers/day.jpg",
		DarkWallpaper:  "/wallpapers/night.jpg",
	}

	if err := applier.Apply(context.Background(), Dark, ""); err != nil {
		t.Fatalf("apply dark failed: %v", err)
	}

	joined := strings.Join(runner.calls, "\n")
	for _, want := range []string{
		"dconf write /org/gnome/desktop/interface/color-scheme 'prefer-dark'",
		"hyprctl hyprpaper wallpaper DP-3,/wallpapers/night.jpg,cover",
		`active_border = "rgba(aeb7c288)"`,
		`inactive_border = "rgba(7a859433)"`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected command %q in:\n%s", want, joined)
		}
	}
}

func TestApplyRejectsInvalidScheme(t *testing.T) {
	applier := Applier{Runner: &recordedRunner{}}
	if err := applier.Apply(context.Background(), Scheme("sepia"), ""); err == nil {
		t.Fatal("expected error for invalid scheme")
	}
}

func TestLoadDefaultsReadsJSONAndHandlesMissing(t *testing.T) {
	dir := t.TempDir()
	missing := LoadDefaults(filepath.Join(dir, "missing.json"))
	if missing.LightWallpaper != "" || missing.DarkWallpaper != "" {
		t.Fatalf("expected empty defaults for missing file, got %+v", missing)
	}

	validPath := filepath.Join(dir, "defaults.json")
	if err := os.WriteFile(validPath, []byte(`{"lightWallpaper":"/w/day.jpg","darkWallpaper":"/w/night.jpg"}`), 0o644); err != nil {
		t.Fatalf("write defaults: %v", err)
	}
	got := LoadDefaults(validPath)
	if got.LightWallpaper != "/w/day.jpg" || got.DarkWallpaper != "/w/night.jpg" {
		t.Fatalf("unexpected defaults: %+v", got)
	}

	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{not json`), 0o644); err != nil {
		t.Fatalf("write bad defaults: %v", err)
	}
	bad := LoadDefaults(badPath)
	if bad.LightWallpaper != "" || bad.DarkWallpaper != "" {
		t.Fatalf("expected empty defaults for malformed JSON, got %+v", bad)
	}
}

func TestApplyWithCompositorNoneSkipsHyprctl(t *testing.T) {
	runner := &recordedRunner{
		monitors: `[{"name":"DP-3"}]`,
	}
	applier := Applier{
		Runner:         runner,
		Compositor:     "none",
		FileExists:     func(string) bool { return true },
		LightWallpaper: "/wallpapers/day.jpg",
		DarkWallpaper:  "/wallpapers/night.jpg",
	}

	if err := applier.Apply(context.Background(), Dark, ""); err != nil {
		t.Fatalf("apply dark failed: %v", err)
	}

	joined := strings.Join(runner.calls, "\n")
	if !strings.Contains(joined, "dconf write /org/gnome/desktop/interface/color-scheme 'prefer-dark'") {
		t.Fatalf("expected dconf call, got:\n%s", joined)
	}
	if strings.Contains(joined, "hyprctl") {
		t.Fatalf("expected no hyprctl calls when compositor is none, got:\n%s", joined)
	}
}
