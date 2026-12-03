package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	typedhealth "github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localwait"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
)

func selectStatusMachine(machines []localapi.MachineStatus, target string) (localapi.MachineStatus, error) {
	return localwait.ResolveMachine(machines, target)
}

// writeStatus prints the snapshot. sshChecked: SSH was asked just now; stored readiness only says it is set up ("on").
func writeStatus(output io.Writer, snapshot localapi.Snapshot, sshChecked bool) {
	fmt.Fprintf(output, "Daemon: %s  Generation: %d  Observed: %s\n", snapshot.DaemonState, snapshot.Generation, snapshot.ObservedAt.Format(time.RFC3339))
	for _, health := range snapshot.Health {
		fmt.Fprintf(output, "Health: %s: %s  Recovery: %s\n", health.Severity, health.Title, health.Recovery)
	}
	for _, machine := range snapshot.Machines {
		path, ssh := statusPath(machine), machine.SSHReadiness
		if ssh == "ready" && !sshChecked {
			ssh = "on"
		}
		observed := "never"
		if machine.LastObservedAt != nil {
			observed = machine.LastObservedAt.Format(time.RFC3339)
		}
		fmt.Fprintf(output, "\n%s (%s)\n", machine.Alias, machine.ID)
		fmt.Fprintf(output, "  Runtime: %s  Eligible: %t  Generation: %d  Last observed: %s\n", machine.RuntimeState, machine.Eligible, machine.Generation, observed)
		fmt.Fprintf(output, "  Path: %s  Consumers: %d  Transfer: %s  Preview: %s  SSH: %s\n", path, machine.ActiveConsumers, machine.TransferReadiness, machine.PreviewReadiness, ssh)
		if len(machine.Tags) > 0 {
			fmt.Fprintf(output, "  Tags: %s\n", strings.Join(machine.Tags, ", "))
		}
		for _, health := range machine.Health {
			fmt.Fprintf(output, "  Health: %s: %s  Recovery: %s\n", health.Severity, health.Title, health.Recovery)
		}
	}
}

// statusPath is the machine's path as pb status and pb doctor print it: direct, relay/<region>, wss, a
// per-path consumer summary, or none.
func statusPath(machine localapi.MachineStatus) string {
	if len(machine.TransportConsumers) > 0 {
		return transportConsumerSummary(machine.TransportConsumers)
	}
	if machine.RelayRegion != "" {
		return machine.SelectedPath + "/" + machine.RelayRegion
	}
	return machine.SelectedPath
}

// machineNoPath is the machine's no_path health item: this computer recently failed to reach it.
func machineNoPath(machine localapi.MachineStatus) (localapi.HealthItem, bool) {
	for _, item := range machine.Health {
		if item.Code == localapi.NoPathCode {
			return item, true
		}
	}
	return localapi.HealthItem{}, false
}

// doctorPeerPathsCheck reports, with no machine selected, the path to every machine in use: a machine this
// computer failed to reach is a failure while Paperboat lists it online (a test Mac 2026-11-05: pb doctor said
// healthy while pb status said Path none and every connection failed). One it lists offline is only named: it is
// asleep or shut down, and this computer is not at fault (smoke 11-26: a sleeping test Mac made a healthy computer
// unhealthy). A removed machine is not reported.
func doctorPeerPathsCheck(machines []localapi.MachineStatus, now time.Time) doctorpkg.Check {
	check := doctorpkg.Check{Category: "transport", Code: "peer_paths", Status: doctorpkg.StatusPass}
	var unreachable, offline, paths []string
	recovery := ""
	for _, machine := range machines {
		if item, ok := machineNoPath(machine); ok {
			switch machine.RuntimeState {
			case "offline", "stopped":
				offline = append(offline, machine.Alias)
			case "failed": // revoked or deleted
			default:
				unreachable = append(unreachable, machine.Alias)
				recovery = item.Recovery
			}
		} else if machine.SelectedPath != "none" {
			paths = append(paths, machine.Alias+" "+machine.SelectedPath) // relay detail stays in pb status
		}
	}
	switch {
	case len(unreachable) == 1:
		check.Status, check.Summary, check.Recovery = doctorpkg.StatusFail, "No path to "+unreachable[0]+": the last connection attempt failed.", recovery
		check.Fix = "pb doctor " + unreachable[0]
	case len(unreachable) > 1:
		check.Status, check.Summary = doctorpkg.StatusFail, "No path to "+strings.Join(unreachable, ", ")+": the last connection attempts failed."
		check.Recovery = "Check that these machines are online and that UDP and HTTPS to the relays are allowed."
		check.Fix = "pb doctor " + unreachable[0]
	case len(paths) == 0:
		check.Summary = "No connection to another machine is in use."
	default:
		check.Summary = "Paths: " + strings.Join(paths, ", ") + "."
	}
	if example, stale := peersNotReached(machines, now); check.Status == doctorpkg.StatusPass && stale {
		check.Status = doctorpkg.StatusWarning
		check.Summary = fmt.Sprintf("No online machine was reached in the last %d minutes; the last attempt to %s failed.", config.PeerReachWindowMinutes, example)
		check.Recovery = "Run `pb doctor " + example + "` for a live check of that machine."
		check.Fix = "pb doctor " + example
	}
	switch {
	case len(offline) == 1:
		check.Summary += " " + offline[0] + " is offline."
	case len(offline) > 1:
		check.Summary += " " + strings.Join(offline, ", ") + " are offline."
	}
	if len(check.Summary) > 512 {
		check.Summary = check.Summary[:509] + "..."
	}
	return check
}

// peersNotReached reports, from the daemon's passive record only (no probing), that this computer tried to connect to
// online machines inside the window and reached none of them, with one machine it failed to reach. An idle computer
// that has not tried is not stale. Prior art: Tailscale's health warnings report a lost connection from the last
// handshake, not from a probe (health/warnings.go).
func peersNotReached(machines []localapi.MachineStatus, now time.Time) (string, bool) {
	window := time.Duration(config.PeerReachWindowMinutes) * time.Minute
	example := ""
	for _, machine := range machines {
		if !machine.Eligible || machine.RuntimeState != "ready" {
			continue
		}
		if machine.LastReachedAt != nil && now.Sub(*machine.LastReachedAt) < window {
			return "", false
		}
		if example == "" && machine.LastFailedAt != nil && now.Sub(*machine.LastFailedAt) < window {
			example = machine.Alias
		}
	}
	return example, example != ""
}

func transportConsumerSummary(consumers []localapi.TransportConsumer) string {
	parts := make([]string, 0, len(consumers))
	for _, consumer := range consumers {
		path := consumer.Path
		if consumer.RelayRegion != "" {
			path += "/" + consumer.RelayRegion
		}
		parts = append(parts, fmt.Sprintf("%s=%d", path, consumer.ActiveConsumers))
	}
	return strings.Join(parts, ", ")
}

const (
	doctorRunTimeout              = 20 * time.Second
	doctorProbeTimeout            = 10 * time.Second
	doctorPathReachabilityTimeout = 8 * time.Second
	// doctorPresenceTimeout bounds all of peer_paths' server lookups, inside its probe timeout.
	doctorPresenceTimeout = 5 * time.Second
)

// repairDownHostd runs the privileged repair only for an installed host service that does not serve: a healthy
// computer, one without the installation and one that could not be checked are never asked for administrator
// approval.
func repairDownHostd(ctx context.Context, probe func(context.Context) (daemoncmd.HostdHealth, error), repair func(context.Context) error) error {
	health, err := probe(ctx)
	if err != nil || !health.Down() {
		return nil
	}
	return repair(ctx)
}

// repairEnrolled runs the privileged repair only for a paired installation. A computer that is not installed or
// not paired has no services to repair: it asks for no administrator approval and the checks say what to do.
func repairEnrolled(ctx context.Context, enrolled func() (bool, error), repair func(context.Context) error) error {
	present, err := enrolled()
	if err != nil || !present {
		return err
	}
	return repair(ctx)
}

func doctorCommandV1() *cobra.Command {
	command := &cobra.Command{
		Use:   "doctor [machine]",
		Short: "Check Paperboat connectivity and readiness",
		Args:  commandArgs(cobra.MaximumNArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			if supportref.FromContext(command.Context()) == "" {
				command.SetContext(supportref.WithContext(command.Context(), supportref.New()))
			}
			writeMachineServicesNotice(command.ErrOrStderr())
			repair, _ := command.Flags().GetBool("repair")
			if repair && len(args) != 0 {
				return localArgumentError("doctor --repair does not accept a machine")
			}
			// A machine its owner stopped (pb service stop) is only reported; --repair starts it again.
			ownerStopped := doctorDependenciesOf(command.Context()).ownerStopped(command.Context())
			var snapshot localapi.Snapshot
			var err error
			startedService := false
			switch {
			case repair:
				// Linux and macOS own no privileged dependency: localDaemonSnapshot reinstalls and restarts a local
				// service that does not answer. Windows first repairs a paired installation's services.
				_, probeErr := readDoctorSnapshot(command)
				_, wasDown := doctorServiceDown(probeErr)
				if ownerStopped {
					if err := doctorDependenciesOf(command.Context()).undoOwnerStop(command.Context()); err != nil {
						return commandPreparationFailure{step: prepareDoctorRepair, cause: err}
					}
					wasDown, ownerStopped = true, false
				}
				if err := doctorDependenciesOf(command.Context()).privilegedRepair(command.Context()); err != nil {
					return commandPreparationFailure{step: prepareDoctorRepair, cause: err}
				}
				_, snapshot, err = localDaemonSnapshot(command, installDependenciesOf(command.Context()).installService)
				startedService = wasDown && err == nil
			case ownerStopped:
			default:
				snapshot, err = readDoctorSnapshot(command)
			}
			var machine *localapi.MachineStatus
			var reportMachine *doctorpkg.Machine
			var probes []doctorpkg.Probe
			var homeRelay *doctorpkg.HomeRelay
			down, serviceDown := doctorServiceDown(err)
			if serviceDown {
				down = doctorInstalledService(command.Context(), down)
			}
			if ownerStopped {
				down, serviceDown = doctorOwnerStoppedCheck(), true
			}
			switch {
			// A repair that could not start the service reports why it failed; on Windows the report says the same.
			case serviceDown && (!repair || localDaemonStopped(err)):
				// Every machine check reads the local service: its absence is the report, beside what can still be checked
				// without it (Windows test machine 2026-11-10: doctor on a machine whose services an interrupted update had
				// stopped said only "could not finish").
				observeLocalDoctorFailure(command.Context(), err)
				probes = doctorStoppedProbes(command, down)
			case err != nil:
				return fmt.Errorf("read local Paperboat diagnostics: %w", err)
			default:
				if snapshot.HomeRelay != nil {
					homeRelay = &doctorpkg.HomeRelay{Region: snapshot.HomeRelay.Region}
				}
				if len(args) == 1 {
					selected, selectErr := selectStatusMachine(snapshot.Machines, args[0])
					if selectErr != nil {
						return selectErr
					}
					machine = &selected
					reportMachine = &doctorpkg.Machine{ID: selected.ID, Alias: selected.Alias}
				}
				probes = doctorProbes(command, snapshot, machine)
			}
			report, err := doctorpkg.Run(command.Context(), doctorpkg.Config{
				Timeout: doctorRunTimeout, ProbeTimeout: doctorProbeTimeout, Clock: time.Now,
				Correlation: func() (string, error) { return supportref.FromContext(command.Context()), nil },
			}, reportMachine, probes)
			if err != nil {
				return err
			}
			doctorOneCauseEach(report.Checks)
			report.Finish()
			report.HomeRelay = homeRelay
			report.StartedService = startedService
			report.Version, report.OS, report.Arch = buildinfo.Version, runtime.GOOS, runtime.GOARCH
			report.Server = doctorServerName(command)
			if directory, dirErr := processDiagnosticsDirectory(command.Context(), command); dirErr == nil {
				report.LastSetupFailure = readSetupFailure(directory)
			}
			if err := report.Validate(); err != nil {
				return err
			}
			recordDoctorResult(command.Context(), report)
			jsonOutput, _ := command.Flags().GetBool("json")
			if jsonOutput {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetEscapeHTML(false)
				if err := encoder.Encode(report); err != nil {
					return err
				}
			} else {
				verbose, _ := command.Flags().GetBool("verbose")
				colour, restore := doctorColour(command.OutOrStdout())
				defer restore()
				host, _ := os.Hostname()
				renderDoctorReport(command.OutOrStdout(), report, doctorRenderOptions{verbose: verbose, colour: colour, host: host})
				writeLastSetupFailure(command.OutOrStdout(), report.LastSetupFailure)
				if verbose {
					writeDoctorTelemetry(command.OutOrStdout())
				}
			}
			if report.NeedsAction {
				return exitCodeError{code: 1}
			}
			return nil
		},
	}
	command.Flags().Bool("json", false, "print JSON")
	command.Flags().Bool("repair", false, "repair a host service that is not serving and start the local daemon, then check (may ask for administrator approval)")
	command.Flags().BoolP("verbose", "v", false, "list every check")
	return command
}

// doctorServerName is the host of the Paperboat server this command talks to.
func doctorServerName(command *cobra.Command) string {
	server, _ := command.Flags().GetString("server")
	if strings.TrimSpace(server) == "" {
		cfg, err := config.Load(configPathFlag(command))
		if err != nil {
			return ""
		}
		server = cfg.ServerURL
	}
	parsed, err := url.Parse(strings.TrimSpace(server))
	if err != nil {
		return ""
	}
	return parsed.Host
}

// doctorStoppedProbes are the checks that need no local service, beside the check that says it is down.
func doctorStoppedProbes(command *cobra.Command, daemon doctorpkg.Check) []doctorpkg.Probe {
	probes := []doctorpkg.Probe{
		{Code: "daemon", Run: func(context.Context) doctorpkg.Check { return daemon }},
		{Code: "authentication", Run: func(ctx context.Context) doctorpkg.Check { return probeDoctorAuthentication(ctx, command) }},
		{Code: "local_state", Run: func(ctx context.Context) doctorpkg.Check { return probeDoctorLocalState(ctx) }},
		{Code: "update_activation", Run: doctorUpdateActivationCheck},
	}
	// The host service does not need the background service, so a dead one is a second problem of its own. A machine
	// its owner stopped has a parked one, which is not news.
	if daemon.Summary != doctorOwnerStoppedSummary {
		probes = append(probes, doctorDependenciesOf(command.Context()).hostd()...)
	}
	return probes
}

func doctorProbes(command *cobra.Command, snapshot localapi.Snapshot, machine *localapi.MachineStatus) []doctorpkg.Probe {
	probes := []doctorpkg.Probe{
		{Code: "authentication", Run: func(ctx context.Context) doctorpkg.Check { return probeDoctorAuthentication(ctx, command) }},
		{Code: "daemon", Run: func(context.Context) doctorpkg.Check { return doctorDaemonCheck(snapshot) }},
		{Code: "local_state", Run: func(ctx context.Context) doctorpkg.Check { return probeDoctorLocalState(ctx) }},
		// The update is this computer's: plain `pb doctor` showed no update check after a rollback (canary-b 2026-11-26).
		{Code: "update_activation", Run: doctorUpdateActivationCheck},
		{Code: "clock", Run: func(ctx context.Context) doctorpkg.Check { return probeDoctorClock(ctx, command) }},
		{Code: "machine_guard_version", Run: func(ctx context.Context) doctorpkg.Check { return probeDoctorGuardVersion(ctx) }},
		{Code: "machine_credentials", Run: func(ctx context.Context) doctorpkg.Check { return probeDoctorCredentials(ctx) }},
		{Code: "local_names", Run: func(ctx context.Context) doctorpkg.Check {
			return doctorLocalNamesCheck(ctx, localAccessDomain(ctx), lookupLocalName)
		}},
		{Code: "udp_ipv4", Run: func(ctx context.Context) doctorpkg.Check {
			return probeDoctorUDP(ctx, "udp4", "0.0.0.0:0", "udp_ipv4", "IPv4")
		}},
		{Code: "udp_ipv6", Run: func(ctx context.Context) doctorpkg.Check {
			return probeDoctorUDP(ctx, "udp6", "[::]:0", "udp_ipv6", "IPv6")
		}},
	}
	probes = append(probes, doctorServiceStartProbes(hostDependenciesOf(command.Context()).goos)...)
	probes = append(probes, doctorDaemonHealthProbes(snapshot.Health)...)
	probes = append(probes, doctorDependenciesOf(command.Context()).linger()...)
	probes = append(probes, doctorCarrierProbes()...)
	probes = append(probes, doctorDependenciesOf(command.Context()).hostd()...)
	probes = append(probes, doctorDependenciesOf(command.Context()).sshSources()...)
	probes = append(probes, doctorpkg.Probe{Code: "managed_ssh_port", Run: doctorSSHPortCheck}, doctorpkg.Probe{Code: "managed_ssh_include", Run: doctorSSHIncludeCheck})
	if _, err := envHookSystemEnv().ReadRecord(); err == nil || isRecipeMachine(command) {
		probes = append(probes, doctorpkg.Probe{Code: "env_system_hook", Run: func(ctx context.Context) doctorpkg.Check {
			return doctorSystemEnvHookCheck(ctx, envHookSystemEnv())
		}})
	}
	sshMachines := snapshot.Machines
	if machine != nil {
		sshMachines = []localapi.MachineStatus{*machine}
	}
	for _, m := range sshMachines {
		if m.SSHReadiness == "ready" && (machine != nil || m.ID == ownMachineID()) {
			probes = append(probes, doctorSSHServerProbe(command, m))
		}
	}
	if machine != nil {
		probes = append(probes, doctorMachineProbes(*machine)...)
		probes = append(probes, doctorPathReachabilityProbes(command, machine.ID)...)
	} else {
		record := doctorDependenciesOf(command.Context()).machineRecord
		probes = append(probes, doctorpkg.Probe{Code: "peer_paths", Run: func(ctx context.Context) doctorpkg.Check {
			machines := doctorServerPresence(ctx, snapshot.Machines, func(ctx context.Context, id string) (api.UserMachine, error) { return record(ctx, command, id) })
			return doctorPeerPathsCheck(machines, time.Now())
		}})
	}
	return probes
}

// doctorServerPresence gives each machine this computer failed to reach, inside either window peer_paths reads, the
// presence the server lists now: the daemon's list lags it by up to its 5-minute safety re-list, because a presence
// change publishes no event. A machine the server does not answer for keeps what the daemon last saw.
func doctorServerPresence(ctx context.Context, machines []localapi.MachineStatus, record func(context.Context, string) (api.UserMachine, error)) []localapi.MachineStatus {
	ctx, cancel := context.WithTimeout(ctx, doctorPresenceTimeout)
	defer cancel()
	current := slices.Clone(machines)
	window := time.Duration(config.PeerReachWindowMinutes) * time.Minute
	for i := range current {
		_, noPath := machineNoPath(current[i])
		failed := current[i].LastFailedAt != nil && time.Since(*current[i].LastFailedAt) < window
		if !noPath && !failed {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		machine, err := record(ctx, current[i].ID)
		switch {
		case api.IsMachineRemoved(err):
			current[i].RuntimeState = "failed"
		case err != nil:
		case machine.Online:
			current[i].RuntimeState = "ready"
		default:
			current[i].RuntimeState = "offline"
		}
	}
	return current
}

// doctorCommandIn is the single pb command a recovery names in backticks, or "" when it names none or several.
func doctorCommandIn(recovery string) string {
	parts := strings.Split(recovery, "`")
	if len(parts) != 3 || !strings.HasPrefix(parts[1], "pb ") {
		return ""
	}
	return parts[1]
}

// doctorDaemonHealthProbes turns every daemon health item at warning or error (a failing or retrying daemon
// step, an outage, the network) into a check naming it, its cause and the user's action; a healthy daemon adds
// none. Prior art: tailscale status prints every health warning (cmd/tailscale/cli/status.go).
func doctorDaemonHealthProbes(items []localapi.HealthItem) []doctorpkg.Probe {
	var probes []doctorpkg.Probe
	for _, item := range items {
		status := doctorpkg.StatusWarning
		switch item.Severity {
		case "error":
			status = doctorpkg.StatusFail
		case "warning":
		default:
			continue
		}
		check := doctorpkg.Check{Category: "daemon", Code: "daemon:" + item.Code, Status: status, Summary: item.Title, Recovery: item.Recovery, Fix: doctorCommandIn(item.Recovery)}
		if check.Recovery == "" {
			check.Recovery, check.Fix = "Run `pb bugreport` to send the details to support.", "pb bugreport"
		}
		probes = append(probes, doctorpkg.Probe{Code: check.Code, Run: func(context.Context) doctorpkg.Check { return check }})
	}
	return probes
}

func doctorPathReachabilityProbes(command *cobra.Command, machineID string) []doctorpkg.Probe {
	return doctorNativeReachabilityProbe(command.Context(), doctorPathReachabilityTimeout, func(ctx context.Context) (tunnel.NativeProbe, error) {
		commandContext := actionContext(command, []string{machineID})
		commandContext.Context = ctx
		dependencies, err := buildDeps(commandContext)
		if err != nil {
			return tunnel.NativeProbe{}, err
		}
		if dependencies.peerLocal == nil {
			return tunnel.NativeProbe{}, errors.New("peer tunnel is unavailable")
		}
		client, err := backendClient(commandContext)
		if err != nil {
			return tunnel.NativeProbe{}, err
		}
		machine, err := resolveUserMachine(ctx, client, machineID)
		if err != nil {
			return tunnel.NativeProbe{}, err
		}
		if !machine.Online {
			return tunnel.NativeProbe{}, errors.New("selected machine is offline")
		}
		target := resolver.ConnectInfo{TargetKind: "machine", MachineID: machine.ID, Machine: machine.Alias, MachineGeneration: uint64(machine.InstallationGeneration), Terminal: &resolver.TerminalTarget{Protocol: "paperboat.health-probe.v1", EnvironmentID: machine.EnvironmentID}}
		return probeDaemonPeer(ctx, dependencies.peerLocal, target, "doctor_native")
	})
}

func doctorNativeReachabilityProbe(parent context.Context, timeout time.Duration, load func(context.Context) (tunnel.NativeProbe, error)) []doctorpkg.Probe {
	return []doctorpkg.Probe{{Code: "peer_reachability", Run: func(probeCtx context.Context) doctorpkg.Check {
		if parent == nil || probeCtx == nil || timeout <= 0 || load == nil {
			return doctorpkg.Check{Category: "transport", Code: "peer_reachability", Status: doctorpkg.StatusUnavailable, Summary: "Native peer reachability could not be checked."}
		}
		ctx, cancel := context.WithTimeout(probeCtx, timeout)
		defer cancel()
		stopParentCancellation := context.AfterFunc(parent, cancel)
		defer stopParentCancellation()
		if parent.Err() != nil {
			cancel()
		}
		result, err := load(ctx)
		if stopped := ctx.Err(); stopped != nil {
			// The AfterFunc can cancel ctx before the parent's own deadline reaches it; the parent's
			// error is the reason then, so a parent timeout is reported as a timeout.
			if parentErr := parent.Err(); parentErr != nil {
				stopped = parentErr
			}
			cause := err
			if cause == nil {
				cause = stopped
			} else if cause != stopped {
				cause = errors.Join(cause, stopped)
			}
			if !errorreport.HTTPAttemptObserved(cause) {
				errorreport.Current().ObserveFailure(ctx, "pb", "doctor", "peer_connect", "command_failed", cause)
			}
			if errors.Is(stopped, context.DeadlineExceeded) {
				// Trying for the whole window and not connecting is an observation, not an unknown.
				return doctorpkg.Check{Category: "transport", Code: "peer_reachability", Status: doctorpkg.StatusFail, Summary: "Could not connect to the selected machine in time.", Recovery: doctorPeerUnreachableRecovery}
			}
			return doctorpkg.Check{Category: "transport", Code: "peer_reachability", Status: doctorpkg.StatusUnavailable, Summary: "Native peer reachability check was canceled."}
		}
		if err != nil {
			errorreport.Current().ObserveFailure(ctx, "pb", "doctor", "peer_connect", "command_failed", err)
			return doctorpkg.Check{Category: "transport", Code: "peer_reachability", Status: doctorpkg.StatusFail, Summary: "Could not establish an authenticated native connection to the selected machine.", Recovery: doctorPeerUnreachableRecovery}
		}
		return doctorPeerCheck(result)
	}}}
}

const doctorPeerUnreachableRecovery = "Check that the machine is online and that this network allows UDP and HTTPS to the relays."

func doctorPeerCheck(result tunnel.NativeProbe) doctorpkg.Check {
	check := doctorpkg.Check{Category: "transport", Code: "peer_reachability", Status: doctorpkg.StatusPass, Summary: "Established an authenticated native connection to the selected machine.", SelectedPath: result.Path}
	switch result.Path {
	case "direct":
	case "peer_relay", "regional_relay":
		check.Summary = "Established an authenticated native connection through a relay; Paperboat keeps retrying a direct one."
	case "unknown":
		check.Summary = "Established an authenticated native connection; its underlay path is not currently observed."
	default:
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "Native connection path could not be classified."
	}
	return check
}

// doctorCredentialFailure says what is wrong when the saved sign-in cannot be used. A sign-in the
// server rejected for good (the usual result of removing the computer from the account in the
// console) is named as such; a missing sign-in points at pb login too.
func doctorCredentialFailure(check doctorpkg.Check, err error) doctorpkg.Check {
	var signedOut *sessionauth.SignedOutError
	// The server rejecting the stored credential at refresh is the same fact as a signed-out sign-in.
	if errors.As(err, &signedOut) || errors.Is(err, api.ErrUnauthenticated) {
		check.Summary = "This computer is signed out: its sign-in was revoked (for example, it was removed from the account)."
		check.Recovery, check.Fix = dashboardEnrollmentGuidance+" That signs in again and adds this computer back.", "pb login"
		return check
	}
	if errors.Is(err, config.ErrCredentialStoreUnavailable) {
		check.Summary = "This session cannot read the operating system's credential store."
		check.Recovery = "On macOS over SSH the login keychain is locked: run `security unlock-keychain`, or use the Mac's own Terminal."
		if runtime.GOOS == "darwin" {
			check.Fix = "security unlock-keychain"
		}
		return check
	}
	if onlyEnvironmentFailureLeaves(err, func(leaf error) bool {
		return leaf == config.ErrNoCredentials || leaf == config.ErrSecretNotFound || leaf == api.ErrUnauthenticated
	}) {
		check.Summary = "This computer is not signed in to Paperboat."
		check.Recovery, check.Fix = dashboardEnrollmentGuidance, "pb login"
	}
	return check
}

func probeDoctorAuthentication(ctx context.Context, command *cobra.Command) doctorpkg.Check {
	check := doctorpkg.Check{Category: "control", Code: "authentication", Status: doctorpkg.StatusFail, Summary: "Paperboat authentication is unavailable.", Recovery: "Check that this account can read its credential store."}
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		errorreport.Current().ObserveFailure(ctx, "pb", "doctor", "command", "command_failed", err)
		check.Summary = "The Paperboat configuration could not be loaded."
		check.Recovery = "Repair or remove the Paperboat config file."
		return check
	}
	if server, _ := command.Flags().GetString("server"); strings.TrimSpace(server) != "" {
		cfg.ServerURL, err = config.NormalizeServerURL(server)
		if err != nil {
			check.Summary = "The configured Paperboat server URL is invalid."
			check.Recovery = "Correct the Paperboat server URL."
			return check
		}
	}
	if strings.TrimSpace(cfg.ServerURL) == "" {
		check.Summary = "The Paperboat server is not configured."
		check.Recovery = "Configure the Paperboat server with --server."
		return check
	}
	auth, err := sessionauth.NewSource(cfg)
	if err != nil {
		errorreport.Current().ObserveFailure(ctx, "pb", "doctor", "command", "command_failed", err)
		return check
	}
	credential, err := auth.Credential()
	if err != nil {
		errorreport.Current().ObserveFailure(ctx, "pb", "doctor", "command", "command_failed", err)
		// An access token that expired while the network was blocked cannot refresh: that is the server being
		// unreachable (a captive portal, a proxy), not a broken local credential store.
		var transport *url.Error
		if errors.As(err, &transport) {
			return doctorServerFailure(ctx, cfg.ServerURL, check, err)
		}
		return doctorCredentialFailure(check, err)
	}
	if _, err := api.New(cfg.ServerURL, credential, nil).Me(ctx); err != nil {
		return doctorServerFailure(ctx, cfg.ServerURL, check, err)
	}
	return doctorpkg.Check{Category: "control", Code: "authentication", Status: doctorpkg.StatusPass, Summary: "The Paperboat server accepted the current credential."}
}

// doctorServerFailure says why a request to the Paperboat server failed: the configured proxy, an outdated version,
// a captive portal answering in the server's place, or a plain network problem.
func doctorServerFailure(ctx context.Context, serverURL string, check doctorpkg.Check, err error) doctorpkg.Check {
	if diagnosis, ok := doctorProxyDiagnosis(err); ok {
		check.Summary = "The Paperboat server is unreachable through the configured proxy."
		check.Recovery = diagnosis.Recovery
	} else if outdated := doctorUnsupportedVersion(err); outdated != nil {
		check.Summary = "This Paperboat version is no longer supported by the server."
		check.Recovery, check.Fix = "Run `pb update` to install a supported release.", "pb update"
	} else if errors.Is(err, api.ErrUnauthenticated) {
		return doctorCredentialFailure(check, err)
	} else if api.CaptivePortal(ctx, serverURL, nil) {
		check.Summary = api.CaptivePortalMessage + "."
		check.Recovery = "Complete the network sign-in in a browser."
	} else {
		check.Summary = "The Paperboat server did not accept the authenticated health check."
		check.Recovery = "Check this computer's network access to the Paperboat server."
	}
	return check
}

func probeDoctorLocalState(ctx context.Context) doctorpkg.Check {
	state := collectLocalDoctor(ctx)
	if state.SetupState == "configured" && state.IdentityState == "valid" {
		if check, failing := doctorHostStepsCheck(state.hostSteps); failing {
			return check
		}
		return doctorpkg.Check{Category: "local", Code: "local_state", Status: doctorpkg.StatusPass, Summary: "Local Paperboat state and identity are valid."}
	}
	check := doctorpkg.Check{Category: "local", Code: "local_state", Status: doctorpkg.StatusWarning, Summary: "Local Paperboat runtime state is not fully configured."}
	action := "run pb setup"
	if len(state.RecoveryActions) > 0 {
		action = state.RecoveryActions[0]
	}
	if state.SetupState == "not_set_up" {
		check.Summary = "This computer is not set up as a Paperboat machine."
	}
	check.Recovery = sentence(action)
	for _, command := range []string{"pb setup", "pb pair", "pb inbox set <absolute-path>"} {
		if strings.Contains(action, "run "+command) {
			check.Fix = command
		}
	}
	return check
}

func probeDoctorUDP(ctx context.Context, network, address, code, family string) doctorpkg.Check {
	packet, err := (&net.ListenConfig{}).ListenPacket(ctx, network, address)
	if err != nil {
		errorreport.Current().ObserveFailure(ctx, "pb", "doctor", "listener_bind", "command_failed", err)
		return doctorpkg.Check{Category: "network", Code: code, Status: doctorpkg.StatusWarning, Summary: family + " UDP sockets are unavailable.", Recovery: "Check this computer's firewall and network settings."}
	}
	return finishDoctorUDP(ctx, packet, code, family)
}

func finishDoctorUDP(ctx context.Context, packet io.Closer, code, family string) doctorpkg.Check {
	if err := packet.Close(); err != nil {
		errorreport.Current().ObserveFailure(ctx, "pb", "doctor", "listener_bind", "command_failed", err)
		return doctorpkg.Check{Category: "network", Code: code, Status: doctorpkg.StatusWarning, Summary: family + " UDP socket cleanup failed.", Recovery: "Check this computer's firewall and network settings."}
	}
	return doctorpkg.Check{Category: "network", Code: code, Status: doctorpkg.StatusPass, Summary: family + " UDP sockets are available."}
}

func doctorMachineProbes(machine localapi.MachineStatus) []doctorpkg.Probe {
	probes := []doctorpkg.Probe{
		{Code: "machine_runtime", Run: func(context.Context) doctorpkg.Check {
			if machine.Eligible && machine.RuntimeState == "ready" {
				return doctorpkg.Check{Category: "machine", Code: "machine_runtime", Status: doctorpkg.StatusPass, Summary: "The selected machine runtime is ready."}
			}
			return doctorpkg.Check{Category: "machine", Code: "machine_runtime", Status: doctorpkg.StatusFail, Summary: "The selected machine runtime is not ready.", Recovery: "On " + machine.Alias + ", run `pb service start`."}
		}},
		{Code: "selected_path", Run: func(context.Context) doctorpkg.Check {
			switch machine.SelectedPath {
			case "direct":
				return doctorpkg.Check{Category: "transport", Code: "selected_path", Status: doctorpkg.StatusPass, Summary: "The active Paperboat path is direct."}
			case "relay":
				return doctorpkg.Check{Category: "transport", Code: "selected_path", Status: doctorpkg.StatusPass, Summary: "The active Paperboat path uses a regional relay; direct is retried automatically."}
			case "wss":
				return doctorpkg.Check{Category: "transport", Code: "selected_path", Status: doctorpkg.StatusWarning, Summary: "The active Paperboat path uses WebSocket fallback.", Recovery: "Allow outbound UDP on this network; Paperboat retries stronger paths automatically."}
			case "mixed": // open connections use different paths (statusPath lists them)
				return doctorpkg.Check{Category: "transport", Code: "selected_path", Status: doctorpkg.StatusPass, Summary: "The active Paperboat connections use different paths: " + statusPath(machine) + "."}
			default:
				if item, ok := machineNoPath(machine); ok {
					return doctorpkg.Check{Category: "transport", Code: "selected_path", Status: doctorpkg.StatusFail, Summary: item.Title + ".", Recovery: item.Recovery, Fix: doctorCommandIn(item.Recovery)}
				}
				return doctorpkg.Check{Category: "transport", Code: "selected_path", Status: doctorpkg.StatusUnavailable, Summary: "No active Paperboat path is currently observed."}
			}
		}},
		{Code: "nat_mapping_ipv4", Run: func(context.Context) doctorpkg.Check { return doctorNATCheck("ipv4", machine.NATMappingIPv4) }},
		{Code: "nat_mapping_ipv6", Run: func(context.Context) doctorpkg.Check { return doctorNATCheck("ipv6", machine.NATMappingIPv6) }},
		{Code: "captive_portal", Run: func(context.Context) doctorpkg.Check { return doctorCaptivePortalCheck(machine.CaptivePortal) }},
		{Code: "path_mtu", Run: func(context.Context) doctorpkg.Check { return doctorPMTUCheck(machine.PMTU) }},
		{Code: "router_protocol", Run: func(context.Context) doctorpkg.Check { return doctorRouterProtocolCheck(machine.RouterProtocol) }},
		{Code: "router_mapping", Run: func(context.Context) doctorpkg.Check { return doctorRouterMappingCheck(machine.RouterMapping) }},
		{Code: "mapping_lifetime", Run: func(context.Context) doctorpkg.Check { return doctorMappingLifetimeCheck(machine.MappingLifetime) }},
		{Code: "update_health", Run: func(context.Context) doctorpkg.Check { return doctorUpdateHealthCheck(machine.UpdateHealth) }},
	}
	// A ready machine's answer is ssh_server, which asks its sshd: the stored readiness stays when sshd stops.
	if machine.SSHReadiness != "ready" {
		probes = append(probes, doctorpkg.Probe{Code: "ssh_readiness", Run: func(context.Context) doctorpkg.Check {
			if machine.SSHReadiness == "degraded" {
				return doctorpkg.Check{Category: "ssh", Code: "ssh_readiness", Status: doctorpkg.StatusWarning, Summary: "Managed SSH requires attention.", Recovery: "Run `pb ssh doctor " + machine.Alias + "`.", Fix: "pb ssh doctor " + machine.Alias}
			}
			return doctorpkg.Check{Category: "ssh", Code: "ssh_readiness", Status: doctorpkg.StatusUnavailable, Summary: "Managed SSH readiness is unavailable."}
		}})
	}
	return probes
}

func doctorRouterProtocolCheck(value string) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "router_protocol"}
	switch value {
	case "pcp":
		check.Status = doctorpkg.StatusPass
		check.Summary = "The verified router mapping uses PCP."
	case "nat_pmp":
		check.Status = doctorpkg.StatusPass
		check.Summary = "The verified router mapping uses NAT-PMP."
	case "upnp":
		check.Status = doctorpkg.StatusPass
		check.Summary = "The verified router mapping uses UPnP."
	case "none":
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "This network did not provide a router mapping protocol."
	default:
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "The router mapping protocol could not be observed."
	}
	return check
}

func doctorMappingLifetimeCheck(value string) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "mapping_lifetime"}
	switch value {
	case "30s_to_2m", "2m_to_10m", "over_10m":
		check.Status = doctorpkg.StatusPass
		check.Summary = "The authenticated UDP mapping lifetime supports adaptive keepalive."
	case "under_30s":
		check.Status = doctorpkg.StatusWarning
		check.Summary = "The authenticated UDP mapping lifetime is short."
		check.Recovery = "Keep relay fallback available; check router UDP timeout settings if direct connections are unstable."
	default:
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "An authenticated UDP mapping lifetime measurement is not available."
	}
	return check
}

func doctorRouterMappingCheck(value string) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "router_mapping"}
	switch value {
	case "verified":
		check.Status = doctorpkg.StatusPass
		check.Summary = "A router mapping was verified from the owned direct-path socket."
	case "unreachable":
		check.Status = doctorpkg.StatusWarning
		check.Summary = "A router mapping could not be verified from outside the local network."
		check.Recovery = "Check router and firewall UDP policy; relay fallback remains available."
	case "untrusted":
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "Router mapping is disabled on this network by Paperboat policy."
	case "unavailable":
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "This network does not provide a usable router mapping."
	default:
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "Router mapping status could not be observed."
	}
	return check
}

func doctorUpdateHealthCheck(value string) doctorpkg.Check {
	check := doctorpkg.Check{Category: "update", Code: "update_health"}
	switch value {
	case "healthy":
		check.Status = doctorpkg.StatusPass
		check.Summary = "Signed update health is ready."
	case "recovery_required":
		check.Status = doctorpkg.StatusFail
		check.Summary = "Signed update recovery requires attention."
		check.Recovery, check.Fix = "Run `pb update` to install the current signed release.", "pb update"
	default:
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "Signed update health is unavailable."
	}
	return check
}

// doctorUpdateActivationCheck reports an activation in its stability window (canary update 11-26: doctor
// said nothing while transfers and status looked stuck for 10 minutes).
func doctorUpdateActivationCheck(ctx context.Context) doctorpkg.Check {
	check := doctorpkg.Check{Category: "update", Code: "update_activation", Status: doctorpkg.StatusUnavailable, Summary: "The updater could not be asked about updates."}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client, err := newUpdateControlClient(ctx, 5*time.Second)
	if err != nil {
		return check
	}
	response, err := client.Status(ctx)
	if err != nil {
		return check
	}
	check.Status, check.Summary = doctorpkg.StatusPass, noUpdateSummary
	if response.Pending {
		return doctorUpdateActivationPending(response.Transaction.CandidateVersion, response.Transaction.HealthDeadline, time.Now())
	}
	if response.ActivationFailure != "" && response.Transaction.FailedVersion != "" {
		return doctorUpdateRolledBack(response.ActivationFailure, response.Transaction, response.ActivationOutput)
	}
	return check
}

func doctorUpdateRolledBack(failure string, state workerupdate.TransactionState, output string) doctorpkg.Check {
	failed := failedUpdate{Version: state.FailedVersion, Step: state.FailedStep, Reason: state.FailedReason, RolledBackAt: state.UpdatedAt, Output: output}
	summary := failed.text(failure)
	if line := failed.lastOutputLine(); line != "" {
		summary += " Its last output: " + line
	}
	return doctorpkg.Check{Category: "update", Code: "update_activation", Status: doctorpkg.StatusWarning, Summary: summary, Recovery: "Run `pb update` to retry.", Fix: "pb update"}
}

func doctorUpdateActivationPending(version string, deadline, now time.Time) doctorpkg.Check {
	subject := "An update is "
	if version != "" {
		subject = "Update " + version + " "
	}
	return doctorpkg.Check{Category: "update", Code: "update_activation", Status: doctorpkg.StatusPending,
		Summary: subject + activationFinishingText(deadline, now) + "."}
}

func doctorNATCheck(family, mapping string) doctorpkg.Check {
	base := doctorpkg.Check{Category: "network", Code: "nat_mapping_" + family}
	switch mapping {
	case "endpoint_independent":
		base.Status = doctorpkg.StatusPass
		base.Summary = "The observed " + family + " NAT mapping is endpoint-independent."
	case "destination_dependent": // a property of the network, not a problem to fix; relays cover it
		base.Status = doctorpkg.StatusPass
		base.Summary = "The observed " + family + " NAT mapping depends on the destination; relay fallback covers it."
	default:
		base.Status = doctorpkg.StatusUnavailable
		base.Summary = "The " + family + " NAT mapping could not be observed."
	}
	return base
}

func doctorCaptivePortalCheck(value string) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "captive_portal"}
	switch value {
	case "clear":
		check.Status = doctorpkg.StatusPass
		check.Summary = "No captive portal was observed."
	case "suspected":
		check.Status = doctorpkg.StatusWarning
		check.Summary = api.CaptivePortalMessage + "."
		check.Recovery = "Complete the network sign-in in a browser."
	default:
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "Captive portal status could not be observed."
	}
	return check
}

// lookupLocalName resolves one name through the system resolver, as a browser's lookup would.
func lookupLocalName(ctx context.Context, name string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, name)
}

// doctorLocalNamesCheck: the names of local browser access (<machine>.<domain>) are a public wildcard that answers the
// loopback gateway, so they fail offline and behind DNS-rebinding filters that drop private answers (F21-50). The check
// resolves one such name and says what to do when it does not come back as the gateway.
func doctorLocalNamesCheck(ctx context.Context, domain string, lookup func(context.Context, string) ([]string, error)) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "local_names"}
	if domain == "" {
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "Local browser names are not set up on this computer."
		return check
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	name := "dns-check." + domain
	addresses, err := lookup(ctx, name)
	if err == nil && slices.Contains(addresses, splitdns.BrowserGatewayIP) {
		check.Status = doctorpkg.StatusPass
		check.Summary = "Local browser names resolve to this computer."
		return check
	}
	check.Status = doctorpkg.StatusWarning
	// An answer that is empty, missing or not the gateway while the resolver is reachable is what a rebind-protecting
	// resolver (dnsmasq --stop-dns-rebind, Pi-hole, router "DNS rebind protection") does to a public name answering 127.x.
	var dnsErr *net.DNSError
	if err == nil || (errors.As(err, &dnsErr) && dnsErr.IsNotFound) {
		check.Summary = "Your DNS resolver blocks private answers (DNS rebinding protection), so names under " + domain + " do not resolve here."
		check.Recovery = "Allow " + domain + " in your router or Pi-hole, or use the machine's 127.100.x.y address (`pb resolve <machine>`) with `pb access machine`. Machine access with pb does not use these names."
		check.Fix = "pb resolve <machine>"
		return check
	}
	check.Summary = "Local browser names under " + domain + " do not resolve here (no internet DNS?): " + err.Error() + "."
	check.Recovery = "Check this computer's internet DNS, or use the machine's address from `pb resolve <machine>`. Machine access with pb does not use these names."
	check.Fix = "pb resolve <machine>"
	return check
}

func doctorPMTUCheck(value string) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "path_mtu"}
	switch value {
	case "standard", "extended":
		check.Status = doctorpkg.StatusPass
		check.Summary = "The authenticated path MTU is suitable for direct QUIC."
	case "minimum_1200":
		check.Status = doctorpkg.StatusWarning
		check.Summary = "The authenticated path supports only the minimum QUIC packet size."
		check.Recovery = "Check VPN and router MTU settings; relay fallback remains available."
	case "below_quic_floor":
		check.Status = doctorpkg.StatusFail
		check.Summary = "The authenticated path MTU is below the QUIC minimum."
		check.Recovery = "Check VPN and router MTU settings."
	default:
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "An authenticated path MTU measurement is not available."
	}
	return check
}

type proxyDoctorDiagnosis struct {
	State    string `json:"state"`
	Recovery string `json:"recovery"`
}

func doctorProxyDiagnosis(err error) (proxyDoctorDiagnosis, bool) {
	var proxyErr *httptransport.ProxyError
	if !errors.As(err, &proxyErr) {
		return proxyDoctorDiagnosis{}, false
	}
	switch proxyErr.Failure {
	case httptransport.ProxyAutomaticConfigurationUnsupported:
		return proxyDoctorDiagnosis{
			State:    "pac_unsupported",
			Recovery: "This network requires PAC/WPAD, which Paperboat does not execute. Configure a credential-free explicit HTTPS proxy with HTTPS_PROXY (or PAPERBOAT_HTTPS_PROXY for a managed service).",
		}, true
	case httptransport.ProxyAuthenticationRequired:
		return proxyDoctorDiagnosis{
			State:    "authentication_required",
			Recovery: "The configured proxy requires authentication, which Paperboat does not accept in proxy URLs. Configure a credential-free explicit proxy.",
		}, true
	case httptransport.ProxyUnreachable:
		return proxyDoctorDiagnosis{
			State:    "unreachable",
			Recovery: "The configured proxy did not accept the connection. Start it, or remove HTTPS_PROXY (PAPERBOAT_HTTPS_PROXY for a managed service) and the system proxy setting.",
		}, true
	case httptransport.ProxyInvalid:
		return proxyDoctorDiagnosis{
			State:    "invalid_configuration",
			Recovery: "Configure a credential-free http:// or https:// proxy URL with no path, query, or fragment.",
		}, true
	default:
		return proxyDoctorDiagnosis{}, false
	}
}

type localDoctorReport struct {
	failure error
	// hostSteps are the host runtime's failing steps (degraded or down typed health dimensions).
	hostSteps              []typedhealth.Alert
	StateRoot              string   `json:"state_root,omitempty"`
	SetupState             string   `json:"setup_state"`
	MachineID              string   `json:"machine_id,omitempty"`
	EnvironmentID          string   `json:"environment_id,omitempty"`
	InstallationGeneration int64    `json:"installation_generation,omitempty"`
	IdentityState          string   `json:"identity_state"`
	CredentialState        string   `json:"machine_control_credential"`
	InboxPath              string   `json:"inbox_path,omitempty"`
	InboxState             string   `json:"inbox_state"`
	ConfigService          string   `json:"config_service"`
	HostRuntime            string   `json:"host_runtime"`
	TrackedSessions        uint64   `json:"tracked_sessions"`
	ActiveProcesses        uint64   `json:"active_processes"`
	ActiveAttachments      uint64   `json:"active_attachments"`
	ActiveUploads          uint64   `json:"active_uploads"`
	WorkloadCounts         string   `json:"workload_counts_state"`
	RecoveryActions        []string `json:"recovery_actions,omitempty"`
}

func collectLocalDoctor(ctx context.Context) (report localDoctorReport) {
	defer func() { observeLocalDoctorFailure(ctx, report.failure) }()
	report = localDoctorReport{SetupState: "not_set_up", IdentityState: "missing", CredentialState: "missing", InboxState: "unconfigured", ConfigService: "not_installed", HostRuntime: "not_paired", WorkloadCounts: "unavailable"}
	stateRoot := strings.TrimSpace(os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT"))
	if stateRoot == "" {
		root, err := helperconfig.DefaultStateRoot(os.Getenv)
		if err != nil {
			report.failure = err
			report.SetupState = "error"
			report.RecoveryActions = append(report.RecoveryActions, "set PAPERBOAT_RUNTIME_STATE_ROOT to an absolute private directory")
			return report
		}
		stateRoot = root
	}
	report.StateRoot = stateRoot
	identityPath := filepath.Join(stateRoot, "machine-identity.json")
	registrationPath := filepath.Join(stateRoot, "machine-registration.json")
	if _, err := os.Lstat(registrationPath); err != nil {
		if err = atomicfile.AbsentOrBlocked(registrationPath, err); errors.Is(err, os.ErrNotExist) {
			report.RecoveryActions = append(report.RecoveryActions, "run pb setup")
		} else {
			report.failure = err
			report.SetupState, report.IdentityState = "unavailable", "unavailable"
			report.RecoveryActions = append(report.RecoveryActions, "check access to the Paperboat state directory before changing this installation")
		}
		return report
	}
	if info, err := os.Lstat(identityPath); err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		report.failure = err
		report.SetupState, report.IdentityState = "invalid", "invalid"
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			report.SetupState, report.IdentityState = "unavailable", "unavailable"
			report.RecoveryActions = append(report.RecoveryActions, "check access to the Paperboat state directory before changing this installation")
			return report
		}
		report.RecoveryActions = append(report.RecoveryActions, "restore the original machine identity or revoke and set up this installation again")
		return report
	}
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		report.failure = err
		report.SetupState, report.IdentityState = "unavailable", "unavailable"
		if err == identity.ErrInvalidStore || err == identity.ErrKeyConflict {
			report.SetupState, report.IdentityState = "invalid", "invalid"
		}
		report.RecoveryActions = append(report.RecoveryActions, "repair ownership and permissions of the Paperboat state directory")
		return report
	}
	registration, err := store.Registration()
	if err != nil {
		report.failure = err
		report.SetupState, report.IdentityState = "unavailable", "unavailable"
		if err == identity.ErrInvalidStore || err == identity.ErrKeyConflict {
			report.SetupState, report.IdentityState = "invalid", "invalid"
			report.RecoveryActions = append(report.RecoveryActions, "revoke the invalid machine registration and run pb setup")
		} else {
			report.RecoveryActions = append(report.RecoveryActions, "check access to the machine registration before changing this installation")
		}
		return report
	}
	report.SetupState, report.IdentityState = "configured", "valid"
	report.MachineID, report.EnvironmentID = registration.MachineID, registration.EnvironmentID
	report.InstallationGeneration = registration.InstallationGeneration
	report.InboxPath = registration.InboxPath
	if err := inbox.ValidatePath(registration.InboxPath); err != nil {
		report.failure = errors.Join(report.failure, err)
		report.InboxState = "unsafe_or_unavailable"
		report.RecoveryActions = append(report.RecoveryActions, "run pb inbox set <absolute-path> with a private writable directory")
	} else {
		report.InboxState = "ready"
	}
	if control, err := store.MachineControl(serverclock.Now().UTC(), time.Hour); err == nil {
		if control.ExpiresAt.Before(serverclock.Now().UTC()) {
			report.CredentialState = "grace"
		} else {
			report.CredentialState = "valid"
		}
	} else if registration.MachineID != "" {
		report.failure = errors.Join(report.failure, err)
		report.CredentialState = "invalid_or_expired"
		report.RecoveryActions = append(report.RecoveryActions, "run pb pair to renew host authority")
	}
	if runtime.GOOS == "windows" {
		report.ConfigService = windowsConfigServiceStatus()
		if report.ConfigService == "invalid" {
			report.RecoveryActions = append(report.RecoveryActions, "repair the Windows config-sync service")
		}
	} else if home, homeErr := os.UserHomeDir(); homeErr == nil {
		definition := filepath.Join(home, ".config", "systemd", "user", service.ConfigUnit)
		if root := service.UserServiceRoot(runtime.GOOS, home, os.Geteuid()); root != home {
			definition = filepath.Join(root, "etc", "systemd", "system", service.ConfigUnit)
		}
		if runtime.GOOS == "darwin" {
			definition = filepath.Join(home, "Library", "LaunchAgents", service.ConfigLabel+".plist")
		}
		if info, err := os.Lstat(definition); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			report.ConfigService = localConfigServiceState()
		} else if err == nil {
			report.ConfigService = "invalid"
			report.RecoveryActions = append(report.RecoveryActions, "repair the config-sync service definition")
		} else if !errors.Is(err, os.ErrNotExist) {
			report.failure = errors.Join(report.failure, err)
			report.ConfigService = "unavailable"
			report.RecoveryActions = append(report.RecoveryActions, "check access to the config-sync service definition")
		}
	} else {
		report.failure = errors.Join(report.failure, homeErr)
		report.ConfigService = "unavailable"
	}
	inspectLocalRuntimeHealth(ctx, &report, stateRoot)
	return report
}

func localConfigServiceState() string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if runtime.GOOS == "linux" {
		arguments := []string{"is-active", service.ConfigUnit}
		if service.UserSystemdController(nil, service.ConfigUnit, os.Geteuid()).User {
			arguments = append([]string{"--user"}, arguments...)
		}
		query := exec.CommandContext(ctx, "systemctl", arguments...) // other-os: Linux only.
		prepareConfigServiceQuery(query)
		output, err := query.Output()
		state := strings.TrimSpace(string(output))
		if err == nil && state == "active" {
			return "active"
		}
		if state == "inactive" || state == "failed" || state == "activating" || state == "deactivating" {
			return "installed_inactive"
		}
		return "unavailable"
	}
	if runtime.GOOS == "windows" {
		return windowsConfigServiceStatus()
	}
	account, err := user.Current()
	if err != nil {
		return "installed_unknown"
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return "installed_unknown"
	}
	// other-os: macOS only.
	if err := exec.CommandContext(ctx, "launchctl", "print", service.UserAgentTarget(uid, service.ConfigLabel)).Run(); err == nil {
		return "active"
	}
	return "installed_inactive"
}

func inspectLocalRuntimeHealth(parent context.Context, report *localDoctorReport, stateRoot string) {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	body, err := requestTunnelHostRuntime(ctx, stateRoot, "/healthz", 64<<10)
	if err != nil {
		report.failure = errors.Join(report.failure, err)
		report.HostRuntime = "unavailable · local runtime could not be reached"
		return
	}
	live, err := decodeTunnelDoctorHealth(bytes.NewReader(body), 64<<10)
	if err != nil || !live {
		if err != nil {
			report.failure = errors.Join(report.failure, err)
		} else {
			report.failure = errors.Join(report.failure, errLocalDoctorHealthInvalid)
		}
		report.HostRuntime = "unhealthy · invalid liveness response"
		return
	}
	report.HostRuntime = "ready"
	body, err = requestTunnelHostRuntime(ctx, stateRoot, tunnelHostDiagnosticsPath, tunnelHostDiagnosticsMaxBytes)
	if err != nil {
		report.failure = errors.Join(report.failure, err)
		report.WorkloadCounts = "unavailable · runtime diagnostics could not be read"
		return
	}
	diagnostics, err := decodeTunnelHostDiagnostics(body)
	if err != nil {
		report.failure = errors.Join(report.failure, err)
		report.WorkloadCounts = "unavailable · invalid runtime diagnostics"
		return
	}
	report.hostSteps = failingHostSteps(diagnostics.Health)
	state := diagnostics.Health.Dimensions.Service
	if state.Status != "" && state.Status != "ready" {
		report.HostRuntime = string(state.Status) + " · " + state.Summary
		if state.RepairAction != "" {
			report.RecoveryActions = append(report.RecoveryActions, state.RepairAction)
		}
	}
	if diagnostics.Workloads == nil {
		report.WorkloadCounts = "unavailable · runtime did not provide workload counts"
		return
	}
	report.WorkloadCounts = "available"
	report.TrackedSessions = diagnostics.Workloads.Sessions
	report.ActiveProcesses = diagnostics.Workloads.Processes
	report.ActiveAttachments = diagnostics.Workloads.Attachments
	report.ActiveUploads = diagnostics.Workloads.Uploads
	if unsaved := diagnostics.Workloads.UnsavedOutputs; unsaved > 0 {
		report.hostSteps = append(report.hostSteps, unsavedOutputStep(unsaved))
	}
}

// unsavedOutputStep names terminals whose output the host cannot store, for as long as it cannot.
func unsavedOutputStep(terminals uint64) typedhealth.Alert {
	return typedhealth.Alert{Dimension: typedhealth.DimensionService, Status: typedhealth.StatusDegraded, Code: "terminal_output_unsaved",
		Summary:      fmt.Sprintf("the output of %d running terminal(s) cannot be saved, so a restart would lose it.", terminals),
		RepairAction: "Check free disk space and disk errors on this machine. Paperboat retries on its own."}
}

// failingHostSteps lists the host's degraded or down health dimensions, the steps pb doctor must name.
// Unknown (not yet observed) and not applicable dimensions are not failures; a dimension suppressed by a
// failing dependency is shown through that dependency.
func failingHostSteps(snapshot typedhealth.HealthSnapshot) []typedhealth.Alert {
	var failing []typedhealth.Alert
	for _, dimension := range typedhealth.Dimensions() {
		alert, ok := snapshot.AlertFor(dimension)
		if ok && (alert.Status == typedhealth.StatusDegraded || alert.Status == typedhealth.StatusDown) && snapshot.Dimensions.Get(dimension).SuppressedBy == "" {
			failing = append(failing, alert)
		}
	}
	return failing
}

// doctorHostStepsCheck fails local_state while the host runtime reports a failing step, naming the first one,
// its cause and the repair action.
func doctorHostStepsCheck(steps []typedhealth.Alert) (doctorpkg.Check, bool) {
	if len(steps) == 0 {
		return doctorpkg.Check{}, false
	}
	summary := "The host runtime reports a failing step (" + string(steps[0].Dimension) + "): " + steps[0].Summary
	if len(steps) > 1 {
		summary += fmt.Sprintf(" (and %d more)", len(steps)-1)
	}
	if len(summary) > 512 {
		summary = strings.ToValidUTF8(summary[:509], "") + "..."
	}
	// A degraded step (an optional host component that failed) degrades only that item: a warning naming it.
	// Only a dimension that is down fails the machine.
	status := doctorpkg.StatusWarning
	for _, step := range steps {
		if step.Status == typedhealth.StatusDown {
			status = doctorpkg.StatusFail
		}
	}
	return doctorpkg.Check{Category: "local", Code: "local_state", Status: status, Summary: summary, Recovery: steps[0].RepairAction, Fix: doctorCommandIn(steps[0].RepairAction)}, true
}

func doctorUserMachine(ctx context.Context, client *api.Client, machineID string) (api.UserMachine, error) {
	machines, err := client.ListUserMachines(ctx)
	if err != nil {
		return api.UserMachine{}, err
	}
	for _, machine := range machines {
		if machine.ID == machineID {
			return machine, nil
		}
	}
	return api.UserMachine{}, errors.New("resolved machine is missing from the account")
}

// doctorUnsupportedVersion returns the server's refusal of an out-of-date client (426 update_required
// or an incompatible protocol), whose cure is `pb update`, not a new sign-in.
func doctorUnsupportedVersion(err error) error {
	var refusal *api.APIError
	if errors.As(err, &refusal) && (refusal.Code == "update_required" || refusal.Code == "incompatible_client_version") {
		return refusal
	}
	var incompatible *api.ErrIncompatibleVersion
	if errors.As(err, &incompatible) {
		return incompatible
	}
	return nil
}
