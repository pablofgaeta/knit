package theme

import (
	"context"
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
		`active_border = "rgba(faf7f2cc)"`,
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
