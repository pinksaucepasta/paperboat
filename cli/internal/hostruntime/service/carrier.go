package service

import (
	"context"
	"path"
	"strings"
)

// generationalUnit reports the roles that run one native unit or service per installed generation, like session
// owners: the carrier and hostd. An update starts and readies the new generation's units before the old
// generation retires, so nothing is refused or paused (make-before-break). Prior art: Teleport graceful
// restart (lib/service/signals.go: the new process serves before the old one shuts down and drains its
// connections) and nginx binary upgrade (~/ref/nginx/src/os/unix/ngx_process_cycle.c: old workers
// finish their connections). Separate units mean the service manager never kills the old process.
func generationalUnit(config Config) bool {
	return config.Kind == CarrierKind || config.Kind == HostdKind
}

// RetiredGenerationLogPath is where launchd writes a generation's unit output (renderLaunchd's StandardOutPath).
func RetiredGenerationLogPath(label string) string { return "/var/log/" + label + ".log" }

// DaemonLogPath is where launchd writes the macOS daemon's output: the user's Library/Logs (Console.app
// lists it); /var/log is root's. The daemon keeps it bounded itself (localdaemon.KeepDaemonLogBounded).
func DaemonLogPath(home string) string {
	return path.Join(home, "Library", "Logs", "Paperboat", "paperboatd.log") // a macOS path on any build host
}

func validateCarrierConfig(config Config) error {
	if config.Kind != CarrierKind {
		return nil
	}
	want := []string{"daemon", "__runtime-carrier", "--generation", config.Generation}
	if config.Instance != "" || len(config.Arguments) != len(want) {
		return ErrInvalidDefinition
	}
	for i := range want {
		if config.Arguments[i] != want[i] {
			return ErrInvalidDefinition
		}
	}
	return nil
}

// LinuxCarrierUnit returns the systemd unit name of one native carrier generation.
func LinuxCarrierUnit(generation string) string {
	return "paperboat-carrier-" + generation + ".service"
}

// CarrierController addresses one native carrier generation of the host. On Linux and
// macOS each generation has its own unit, so a new carrier serves before the old one retires.
func CarrierController(platform, generation string, enrolledUID int, runner Runner) (Controller, error) {
	if enrolledUID < 0 || !validSessionOwnerGeneration(generation) {
		return nil, ErrInvalidDefinition
	}
	switch platform {
	case "linux":
		if runner == nil {
			return nil, ErrInvalidDefinition
		}
		return SystemdController{Runner: runner, Unit: LinuxCarrierUnit(generation)}, nil
	case "darwin":
		if runner == nil {
			return nil, ErrInvalidDefinition
		}
		return LaunchdController{Runner: runner, UID: enrolledUID, Label: CarrierLabel + "." + generation}, nil
	case "windows":
		return windowsSessionOwnerController()
	default:
		return nil, ErrUnsupportedPlatform
	}
}

// HostdController addresses one hostd generation of the host on Linux and macOS.
func HostdController(platform, generation string, enrolledUID int, runner Runner) (Controller, error) {
	if runner == nil || enrolledUID < 0 || !validSessionOwnerGeneration(generation) {
		return nil, ErrInvalidDefinition
	}
	switch platform {
	case "linux":
		return SystemdController{Runner: runner, Unit: "paperboat-hostd-" + generation + ".service"}, nil
	case "darwin":
		return LaunchdController{Runner: runner, UID: enrolledUID, Label: HostdLabel + "." + generation}, nil
	default:
		return nil, ErrUnsupportedPlatform
	}
}

// QuitCarrier asks a carrier generation that is no longer active to exit 0 and stay down.
// SIGQUIT is the graceful-shutdown signal of both nginx and Teleport (lib/service/signals.go).
func QuitCarrier(ctx context.Context, controller Controller) error {
	switch c := controller.(type) {
	case SystemdController:
		if c.Runner == nil {
			return ErrInvalidDefinition
		}
		return c.Runner.Run(ctx, "systemctl", "kill", "--kill-whom=main", "--signal=SIGQUIT", c.unit())
	case LaunchdController:
		if c.Runner == nil {
			return ErrInvalidDefinition
		}
		return c.Runner.Run(ctx, "launchctl", "kill", "SIGQUIT", c.service())
	default:
		return ErrUnsupportedPlatform
	}
}

// WindowsCarrierName is the SCM identity of one carrier generation: an update's candidate runs beside
// the serving generation.
func WindowsCarrierName(generation string) (string, error) {
	return windowsGenerationServiceName("PaperboatCarrier-", generation)
}

// WindowsHostdName is the SCM identity of one hostd generation: an update's new hostd runs
// beside the serving one and takes its listeners over (W21 Part B).
func WindowsHostdName(generation string) (string, error) {
	return windowsGenerationServiceName("PaperboatHostd-", generation)
}

// The SCM identities of the system install's one-per-host services. Whoever registers, queries, stops or removes
// one of them names it through these.
const (
	WindowsUpdaterName     = "PaperboatUpdated"
	WindowsActivatorName   = "PaperboatUpdateActivator"
	WindowsLocalDaemonName = "PaperboatLocalDaemon"
)

func windowsGenerationServiceName(prefix, generation string) (string, error) {
	if !validSessionOwnerGeneration(generation) {
		return "", ErrInvalidDefinition
	}
	return prefix + generation, nil
}

// windowsCarrierNameGeneration is the generation a carrier's SCM name (WindowsCarrierName) carries.
func windowsCarrierNameGeneration(name string) (string, bool) {
	return windowsNameGeneration("PaperboatCarrier-", name)
}

// windowsHostdNameGeneration is the generation a hostd's SCM name (WindowsHostdName) carries.
func windowsHostdNameGeneration(name string) (string, bool) {
	return windowsNameGeneration("PaperboatHostd-", name)
}

func windowsNameGeneration(prefix, name string) (string, bool) {
	if len(name) < len(prefix) || !strings.EqualFold(name[:len(prefix)], prefix) {
		return "", false
	}
	generation := name[len(prefix):]
	if !validSessionOwnerGeneration(generation) {
		return "", false
	}
	return generation, true
}
