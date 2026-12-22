package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/pablofgaeta/knit/runtime/internal/config"
	"github.com/pablofgaeta/knit/runtime/internal/execx"
)

// StateReport aggregates compositor geometry and live Quickshell state.
type StateReport struct {
	Monitors        json.RawMessage `json:"monitors"`
	Layers          json.RawMessage `json:"layers"`
	ActiveWorkspace json.RawMessage `json:"activeWorkspace"`
	Shell           json.RawMessage `json:"shell"`
}

// ShotOptions controls Wayland screen capture.
type ShotOptions struct {
	OutputPath string
	BarOnly    bool
	Region     string
}

// Inspector queries the live Wayland desktop and shell IPC bridge.
type Inspector struct {
	Runner      execx.Runner
	Compositor  string
	Shell       string
	DevPathFile string
	ConfigEnv   string
}

func (i Inspector) resolveConfigPath() string {
	if i.ConfigEnv != "" {
		return i.ConfigEnv
	}
	if i.DevPathFile == "" {
		return ""
	}
	data, err := os.ReadFile(i.DevPathFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// IPC invokes a method on Quickshell's AgentBridge IpcHandler.
func (i Inspector) IPC(ctx context.Context, method string, args ...string) (string, error) {
	if i.Shell == config.ShellNone {
		return "", errors.New("shell backend is disabled")
	}
	if method == "" {
		return "", errors.New("ipc method is required")
	}
	baseArgs := append([]string{"call", "agent", method}, args...)

	if cfg := i.resolveConfigPath(); cfg != "" {
		withPath := append([]string{"ipc", "-p", cfg}, baseArgs...)
		if out, err := i.Runner.Run(ctx, "qs", withPath...); err == nil {
			return strings.TrimSpace(string(out)), nil
		}
	}

	out, err := i.Runner.Run(ctx, "qs", append([]string{"ipc"}, baseArgs...)...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// State queries Hyprland and Quickshell into a single JSON-serializable report.
func (i Inspector) State(ctx context.Context) StateReport {
	report := StateReport{
		Monitors:        json.RawMessage("null"),
		Layers:          json.RawMessage("null"),
		ActiveWorkspace: json.RawMessage("null"),
		Shell:           json.RawMessage("null"),
	}

	if i.Compositor != config.CompositorNone {
		if _, err := i.Runner.LookPath("hyprctl"); err == nil {
			if raw := i.jsonOrNull(ctx, "hyprctl", "monitors", "-j"); raw != nil {
				report.Monitors = raw
			}
			if raw := i.jsonOrNull(ctx, "hyprctl", "layers", "-j"); raw != nil {
				report.Layers = raw
			}
			if raw := i.jsonOrNull(ctx, "hyprctl", "activeworkspace", "-j"); raw != nil {
				report.ActiveWorkspace = raw
			}
		}
	}

	if i.Shell != config.ShellNone {
		if out, err := i.IPC(ctx, "state"); err == nil && json.Valid([]byte(out)) {
			report.Shell = json.RawMessage(out)
		}
	}

	return report
}

// Shot captures the desktop or bar region to a PNG file via grim.
func (i Inspector) Shot(ctx context.Context, opts ShotOptions) (string, error) {
	output := opts.OutputPath
	if output == "" {
		output = "/tmp/knit-inspect.png"
	}

	region := opts.Region
	if opts.BarOnly && region == "" && i.Compositor != config.CompositorNone {
		if _, err := i.Runner.LookPath("hyprctl"); err == nil {
			if out, err := i.Runner.Run(ctx, "hyprctl", "layers", "-j"); err == nil {
				region = extractLayerRegion(out, "shell-bar")
			}
		}
	}

	var args []string
	if region != "" {
		args = []string{"-g", region, output}
	} else {
		args = []string{output}
	}

	if _, err := i.Runner.Run(ctx, "grim", args...); err != nil {
		return "", err
	}
	return output, nil
}

func (i Inspector) jsonOrNull(ctx context.Context, name string, args ...string) json.RawMessage {
	out, err := i.Runner.Run(ctx, name, args...)
	if err != nil {
		return nil
	}
	trimmed := strings.TrimSpace(string(out))
	if !json.Valid([]byte(trimmed)) {
		return nil
	}
	return json.RawMessage(trimmed)
}

func extractLayerRegion(layersJSON []byte, namespace string) string {
	var parsed any
	if err := json.Unmarshal(layersJSON, &parsed); err != nil {
		return ""
	}
	return findNamespaceRegion(parsed, namespace)
}

func findNamespaceRegion(node any, namespace string) string {
	switch v := node.(type) {
	case map[string]any:
		if ns, ok := v["namespace"].(string); ok && ns == namespace {
			x, xok := v["x"].(float64)
			y, yok := v["y"].(float64)
			w, wok := v["w"].(float64)
			h, hok := v["h"].(float64)
			if xok && yok && wok && hok && w > 0 && h > 0 {
				return fmt.Sprintf("%d,%d %dx%d", int(x), int(y), int(w), int(h))
			}
		}
		for _, child := range v {
			if region := findNamespaceRegion(child, namespace); region != "" {
				return region
			}
		}
	case []any:
		for _, child := range v {
			if region := findNamespaceRegion(child, namespace); region != "" {
				return region
			}
		}
	}
	return ""
}
