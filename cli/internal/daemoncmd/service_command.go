package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

const daemonServiceName = "paperboatd"

// Seams for tests: adminDo escalates (sudo/UAC/print) on a role refusal; adminCall is the plain call used for
// status, which any account may ask.
var (
	adminDo   = adminclient.Do
	adminCall = adminapi.Call
)

// ServiceCommand is `pb service`: start/stop take this machine online/offline (paperboatd starts or stops the host
// child and remembers the choice; the service itself keeps running, like `tailscale down`), restart restarts the
// host child, status asks paperboatd. The CLI no longer installs, starts or stops units: an administrator uses the
// service manager for that, and the installer registers the one unit.
func ServiceCommand() *cobra.Command { return serviceCommand() }
func serviceCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "service", Short: "Take this machine online or offline, or show the Paperboat service's state",
		Long: "Asks the Paperboat service (paperboatd) to take this machine online or offline, restart its host, or report its " +
			"state. These are administrator commands: the computer's Paperboat user runs them directly, and an administrator " +
			"runs them with sudo (or from an administrator terminal on Windows), as itself. Other accounts can only read the status."}
	cmd.AddCommand(
		serviceOpCommand("start", "Bring this machine online (undoes pb service stop)", adminapi.OpOnline, "Paperboat started: this machine is online"),
		serviceOpCommand("stop", "Take this machine offline until pb service start; the service keeps running", adminapi.OpOffline, "Paperboat stopped: this machine is offline until `pb service start`"),
		serviceOpCommand("restart", "Restart Paperboat's connection and terminals host on this machine", adminapi.OpRestartHost, "Paperboat restarted"),
		serviceStatusCommand(),
	)
	return cmd
}

const serviceTimeout = 2*time.Minute + 30*time.Second

// ServiceElevationTimeout bounds a service action that may re-run itself elevated (sudo or UAC prompt).
func ServiceElevationTimeout() time.Duration { return serviceTimeout }

// DaemonDegraded is a daemon that is up but reports a problem it cannot clear by itself.
type DaemonDegraded struct{ State, Title, Recovery string }

func (e *DaemonDegraded) Error() string {
	return "The Paperboat local daemon is running but not ready (" + e.State + "): " + e.Title + ". " + e.Recovery + "."
}

func serviceOpCommand(action, short string, op adminapi.Op, message string) *cobra.Command {
	cmd := &cobra.Command{Use: action, Short: short, Args: commandArgs(cobra.NoArgs)}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), serviceTimeout)
		defer cancel()
		do := adminDo
		if op == adminapi.OpOnline {
			do = AdminDoStarting // an administrator's systemctl/launchctl/SCM stop is undone too (P-14)
		}
		if _, err := do(ctx, adminapi.Request{Op: op}); err != nil {
			return err
		}
		return writeDaemonCommandResult(cmd, map[string]any{"service": daemonServiceName, "action": action, "completed": true}, message)
	}
	cmd.Flags().Bool("json", false, "print JSON")
	return cmd
}

func serviceStatusCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "status", Short: "Show whether Paperboat is running and online on this machine", Args: commandArgs(cobra.NoArgs)}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
		defer cancel()
		status, err := AdminStatus(ctx)
		if errors.Is(err, adminapi.ErrUnavailable) {
			message := "the Paperboat service is not running on this computer; start it with `" + adminclient.StartCommand() + "`"
			return writeDaemonCommandResult(cmd, map[string]any{"service": daemonServiceName, "status": "not-running", "running": false,
				"message": message}, "Paperboat service status: not-running ("+message+")")
		}
		if err != nil {
			return err
		}
		state, message := StatusState(status), StatusSentence(status)
		return writeDaemonCommandResult(cmd, map[string]any{"service": daemonServiceName, "status": state, "message": message, "running": true,
			"online": status.Online, "host_running": status.HostRunning, "host_ready": status.HostReady, "sessions": status.Sessions,
			"login_user": status.LoginUser, "stopped_by_owner": !status.Online, "version": status.Version},
			"Paperboat service status: "+state+" ("+message+")")
	}
	cmd.Flags().Bool("json", false, "print JSON")
	return cmd
}

// OwnerStoppedStatus is what `pb service status` and `pb doctor` print for a machine its owner took offline.
const OwnerStoppedStatus = "offline (stopped by owner)"

// StatusSentence is the one-line state of paperboatd's answer.
func StatusSentence(status adminapi.Status) string {
	switch {
	case !status.Online:
		return OwnerStoppedStatus + "; run `pb service start` to bring this machine back online"
	case status.HostReady:
		return "online and ready"
	case status.HostRunning:
		return "starting"
	default:
		return "online, but the host is not running; run `pb doctor --repair`"
	}
}

// StatusState is the machine-readable state scripts compare: running, starting, stopped (by its owner) or degraded.
func StatusState(status adminapi.Status) string {
	switch {
	case !status.Online:
		return "stopped"
	case status.HostReady:
		return "running"
	case status.HostRunning:
		return "starting"
	default:
		return "degraded"
	}
}

// AdminStatus asks paperboatd for its status (any account may).
func AdminStatus(ctx context.Context) (adminapi.Status, error) {
	response, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpStatus})
	if err != nil {
		return adminapi.Status{}, err
	}
	var status adminapi.Status
	if err := json.Unmarshal(response.Result, &status); err != nil {
		return adminapi.Status{}, errors.New("the Paperboat service sent a status this pb cannot read")
	}
	return status, nil
}

func runDaemonCommand() *cobra.Command {
	cmd := localDaemonCommand()
	cmd.Use = "run"
	cmd.Short = "Run Paperboat daemon under service supervision"
	cmd.Hidden = false
	return cmd
}
