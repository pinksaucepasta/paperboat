package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

const (
	doctorOwnerStoppedSummary = "Paperboat is offline (stopped by you): the background service is stopped."
	doctorNotRunningSummary   = "The Paperboat background service is not running, so this computer is offline."
	doctorNotAnsweringSummary = "The Paperboat background service does not answer."
	doctorNotInstalledSummary = "The Paperboat background service is not installed, so this computer is offline."
	hostdAnswersSummary       = "The Paperboat host service answers."
	doctorSkippedPrefix       = "Not checked: "
	noUpdateSummary           = "No update is being activated."
)

// doctorSnapshotWait rides through a restart hand-over without starting anything.
const doctorSnapshotWait = 3 * time.Second

// readDoctorSnapshot reads the local service's state and never starts it: of pb doctor, only --repair may
// (a doctor run after `pb service stop` started the service and reported its own start as "starting",
// 2026-11-30). Prior art: tailscale status and netbird status only read the daemon.
func readDoctorSnapshot(command *cobra.Command) (localapi.Snapshot, error) {
	paths, err := hostDependenciesOf(command.Context()).daemonPaths()
	if err != nil {
		return localapi.Snapshot{}, err
	}
	client, err := localapi.NewClient(paths.SocketPath, 2*time.Second)
	if err != nil {
		return localapi.Snapshot{}, err
	}
	ctx, cancel := context.WithTimeout(command.Context(), doctorSnapshotWait)
	defer cancel()
	snapshot, err := client.Snapshot(ctx)
	switch {
	case err == nil:
		return snapshot, nil
	case localDaemonSocketUnavailable(err):
		return waitForLocalDaemonSnapshot(ctx, client, paths.SocketPath, newLocalDaemonConnectError(ctx, paths.SocketPath, err))
	case isTimeout(err) && command.Context().Err() == nil:
		return localapi.Snapshot{}, newLocalDaemonConnectError(ctx, paths.SocketPath, err)
	}
	return localapi.Snapshot{}, err
}

// doctorInstalledService names the install command for a service that is not registered: pb service start cannot
// start one. When the service manager cannot be asked, the check keeps pb service start.
func doctorInstalledService(ctx context.Context, check doctorpkg.Check) doctorpkg.Check {
	if check.Summary != doctorNotRunningSummary {
		return check
	}
	ctx, cancel := context.WithTimeout(ctx, doctorSnapshotWait)
	defer cancel()
	if installed, err := doctorDependenciesOf(ctx).serviceInstalled(ctx); err == nil && !installed {
		fix := hostruntimecmd.ServiceInstallFix()
		check.Summary, check.Recovery, check.Fix = doctorNotInstalledSummary, "Run `"+fix+"`.", fix
	}
	return check
}

// doctorServiceDown turns a failure to reach the local service into the daemon check that names it. Any other
// failure means doctor could not read this computer at all.
func doctorServiceDown(err error) (doctorpkg.Check, bool) {
	var connect localDaemonConnectError
	if !errors.As(err, &connect) {
		return doctorpkg.Check{}, false
	}
	check := doctorpkg.Check{Category: "local", Code: "daemon", Status: doctorpkg.StatusFail, Summary: doctorNotRunningSummary, Recovery: "Run `pb service start`.", Fix: "pb service start"}
	if !localDaemonSocketUnavailable(connect.cause) {
		check.Summary, check.Recovery, check.Fix = doctorNotAnsweringSummary, "Run `pb service restart`.", "pb service restart"
	}
	return check, true
}

func doctorOwnerStoppedCheck() doctorpkg.Check {
	return doctorpkg.Check{Category: "local", Code: "daemon", Status: doctorpkg.StatusFail, Summary: doctorOwnerStoppedSummary, Recovery: "Run `pb service start`.", Fix: "pb service start"}
}

// doctorDaemonCheck reports the running service's own state. What is wrong inside it is named by one
// daemon:<code> check each (doctorDaemonHealthProbes), so this check never repeats them.
func doctorDaemonCheck(snapshot localapi.Snapshot) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "daemon"}
	switch snapshot.DaemonState {
	case "ready":
		check.Status, check.Summary = doctorpkg.StatusPass, "The background service is ready."
	case "starting":
		check.Status, check.Summary = doctorpkg.StatusPending, "The background service is starting."
	case "awaiting_enrollment":
		check.Status, check.Summary = doctorpkg.StatusWarning, "This computer is waiting to be added to your account."
		check.Recovery, check.Fix = dashboardEnrollmentGuidance, "pb login"
	default:
		if slices.ContainsFunc(snapshot.Health, func(item localapi.HealthItem) bool { return item.Severity == "warning" || item.Severity == "error" }) {
			check.Status, check.Summary = doctorpkg.StatusUnavailable, "The background service is not ready; its failing steps are listed separately."
			return check
		}
		check.Status, check.Summary = doctorpkg.StatusWarning, "The background service is running but not ready."
		check.Recovery, check.Fix = "Run `pb service restart`.", "pb service restart"
	}
	return check
}

// doctorOneCauseEach leaves one line per cause: a check that fails only because of a cause another check already
// names becomes "not checked" and is not counted. A check that would claim success without its prerequisite
// (the account) loses that claim too. Prior art: tailscale hides health warnings behind the one they depend on
// (health/state.go isEffectivelyHealthyLocked).
func doctorOneCauseEach(checks []doctorpkg.Check) {
	find := func(code string) doctorpkg.Check {
		for _, check := range checks {
			if check.Code == code {
				return check
			}
		}
		return doctorpkg.Check{}
	}
	skip := func(reason string, passesToo bool, codes ...string) {
		for i := range checks {
			if slices.Contains(codes, checks[i].Code) && (passesToo || checks[i].Status != doctorpkg.StatusPass) {
				checks[i] = doctorpkg.Check{Category: checks[i].Category, Code: checks[i].Code, Status: doctorpkg.StatusUnavailable, Summary: doctorSkippedPrefix + reason + "."}
			}
		}
	}
	var daemonSteps []string
	for _, check := range checks {
		if strings.HasPrefix(check.Code, "daemon:") {
			daemonSteps = append(daemonSteps, check.Code)
		}
	}
	daemon := find("daemon")
	// pb service start and restart cannot succeed against a dead host service (start asks it first): the one command
	// for both is the repair.
	if hostd := find("hostd"); hostd.Status == doctorpkg.StatusFail && (daemon.Fix == "pb service start" || daemon.Fix == "pb service restart") && daemon.Summary != doctorOwnerStoppedSummary {
		for i := range checks {
			if checks[i].Code == "daemon" {
				checks[i].Recovery, checks[i].Fix = "Run `"+hostd.Fix+"`.", hostd.Fix
			}
		}
	}
	if daemon.Summary == doctorOwnerStoppedSummary {
		skip("Paperboat is stopped", false, "local_state", "machine_credentials", "hostd", "native_carrier", "local_daemon_service_start",
			"machine_guard_version", "managed_ssh", "managed_ssh_sources", "managed_ssh_port", "managed_ssh_include", "logout_survival")
		return
	}
	if authentication := find("authentication"); authentication.Status == doctorpkg.StatusFail && authentication.Fix == "pb login" {
		skip("needs an account", true, "machine_credentials", "peer_paths")
		skip("needs an account", false, append(daemonSteps, "daemon", "local_state")...)
		return
	}
	down := daemon.Summary == doctorNotRunningSummary || daemon.Summary == doctorNotInstalledSummary
	if state := find("local_state"); state.Fix == "pb setup" && down {
		skip("needs pb setup", false, "daemon", "hostd", "native_carrier")
	} else if down || daemon.Summary == doctorNotAnsweringSummary {
		skip("needs the background service", false, "local_state", "native_carrier", "local_daemon_service_start", "peer_paths")
	}
	if credentials := find("machine_credentials"); credentials.Fix == "pb pair" && find("local_state").Fix == "pb pair" {
		skip("the machine needs to sign in again", false, "local_state")
	}
	if find("machine_runtime").Status == doctorpkg.StatusFail {
		skip("the machine is not ready", false, "peer_reachability", "selected_path", "ssh_readiness", "ssh_server", "update_health")
	}
}
