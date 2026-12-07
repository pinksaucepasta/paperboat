package daemoncmd

import (
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

const (
	serviceRunning      = "running"
	serviceStopped      = "stopped"
	serviceNotInstalled = "not-installed"
	// serviceDegraded: one of the two services is up and the other is not.
	serviceDegraded = "degraded"
	// serviceUnknown: the background service runs and the host service could not be checked.
	serviceUnknown = "unknown"

	// repairFix is the only command that brings a dead host service back: pb service restart restarts the
	// background service alone, and pb service start must first reach the host service.
	repairFix = "pb doctor --repair"
)

// serviceStatus is pb service status: the background service (the user daemon), the host service, the overall state
// and, when something is down, the one command that fixes it.
type serviceStatus struct {
	Status string
	Daemon string
	// Hostd is nil when this computer's host service could not be checked.
	Hostd        *HostdHealth
	Problem, Fix string
}

// summarizeServices is "running" only when every service this computer is expected to run is up.
func summarizeServices(daemon string, hostd *HostdHealth) serviceStatus {
	result := serviceStatus{Status: daemon, Daemon: daemon, Hostd: hostd}
	daemonProblem := "The background service is not running."
	if daemon == serviceNotInstalled {
		daemonProblem = "The background service is not installed."
	}
	switch {
	case hostd != nil && hostd.Down():
		failure := "is not running"
		if hostd.Running {
			failure = "does not answer"
		}
		result.Fix = repairFix
		if daemon == serviceRunning {
			result.Status = serviceDegraded
			result.Problem = "The host service " + failure + ", so this computer is offline for exec, files and terminals."
		} else {
			result.Problem = strings.TrimSuffix(daemonProblem, ".") + " and the host service " + failure + ", so this computer is offline."
		}
	case daemon != serviceRunning:
		result.Problem, result.Fix = daemonProblem, "pb service restart"
		if hostd != nil && hostd.Installed {
			result.Status = serviceDegraded
		}
		if daemon == serviceNotInstalled {
			// A restart cannot register a service that is not there.
			result.Fix = hostruntimecmd.ServiceInstallFix()
			if hostd != nil && hostd.Installed {
				result.Fix = repairFix
			}
		}
	case hostd == nil:
		result.Status = serviceUnknown
		result.Problem, result.Fix = "Whether the host service is up could not be checked.", repairFix
	}
	return result
}

func (s serviceStatus) text() string {
	host := "not checked"
	switch {
	case s.Hostd == nil:
	case !s.Hostd.Installed:
		host = "not installed on this computer"
	case s.Hostd.Answering && s.Hostd.Version != "":
		host = "running, answering (" + s.Hostd.Version + ")"
	case s.Hostd.Answering:
		host = "running, answering (version not reported)"
	case s.Hostd.Running:
		host = "running, not answering"
	default:
		host = "not running"
	}
	text := fmt.Sprintf("Paperboat service status: %s\n  Background service: %s\n  Host service:       %s", s.Status, s.Daemon, host)
	if s.Problem != "" {
		text += "\n" + s.Problem + "\n→ fix: " + s.Fix
	}
	return text
}
