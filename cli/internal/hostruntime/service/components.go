package service

import (
	"path"
	"strings"
)

// ComponentController returns the one service-manager controller permitted for
// a service role. Durable roles invoke the installed pb executable through its
// explicit daemon entry point. hostd on Linux and macOS has one unit per
// generation: use HostdController.
func ComponentController(platform, kind string, enrolledUID int, runner Runner) (Controller, error) {
	if runner == nil || enrolledUID < 0 {
		return nil, ErrInvalidDefinition
	}
	switch platform {
	case "linux":
		if kind == UpdaterKind {
			return SystemdController{Runner: runner, Unit: "paperboat-updated.service"}, nil
		}
	case "darwin":
		if kind == UpdaterKind {
			return LaunchdController{Runner: runner, UID: enrolledUID, Label: UpdaterLabel}, nil
		}
	case "windows":
		switch kind {
		case HostdKind, UpdaterKind:
			return WindowsController{}, nil
		}
	default:
		return nil, ErrUnsupportedPlatform
	}
	return nil, ErrInvalidDefinition
}

func updaterControlSocket(platform string) string {
	if platform == "windows" {
		return `\\.\pipe\PaperboatUpdated`
	}
	if platform == "darwin" {
		return path.Join(darwinRunRoot, "paperboat-updated", "control.sock") // a Unix path on any build host
	}
	return path.Join("/run/paperboat-updated", "control.sock")
}

func copyEnvironment(values map[string]string) map[string]string {
	result := make(map[string]string, len(values)+3)
	for key, value := range values {
		if strings.TrimSpace(key) != "" {
			result[key] = value
		}
	}
	return result
}
