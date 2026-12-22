package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// lifecycleCommands are `pb daemon start|stop|restart|status`: start/stop take this machine online/offline (paperboatd
// starts or stops the host child and remembers the choice; the service itself keeps running, like `tailscale down`),
// restart restarts the host child, status asks paperboatd. The CLI does not install or stop units: an administrator
// uses the service manager for that, and the installer registers the one unit.
func lifecycleCommands() []*cobra.Command {
	return []*cobra.Command{
		daemonStartCommand(),
		serviceOpCommand("stop", "Take this machine offline until pb daemon start; the service keeps running", adminapi.OpOffline, "Paperboat stopped: this machine is offline until `pb daemon start`", false),
		serviceOpCommand("restart", "Restart Paperboat's connection and terminals host on this machine", adminapi.OpRestartHost, "Paperboat restarted", true),
		serviceStatusCommand(),
	}
}

const serviceTimeout = 2*time.Minute + 30*time.Second

// ServiceElevationTimeout bounds a service action that may re-run itself elevated (sudo or UAC prompt).
func ServiceElevationTimeout() time.Duration { return serviceTimeout }

// Seams for tests: start and restart poll paperboatd's status every readyPoll for up to readyWait.
var (
	readyPoll = 500 * time.Millisecond
	readyWait = 30 * time.Second
)

// ServiceDegraded is a start or restart that paperboatd acknowledged but whose host did not become ready in time.
// Field is the status item that stayed false.
type ServiceDegraded struct{ Field string }

func (e *ServiceDegraded) Error() string {
	return fmt.Sprintf("Paperboat did not become ready within %s: %s is false; run `pb doctor --repair` and retry", readyWait, e.Field)
}

// failingField names the first status item that keeps the host from being ready.
func failingField(status adminapi.Status) string {
	switch {
	case !status.Online:
		return "Online"
	case !status.HostRunning:
		return "HostRunning"
	case !status.Sessions:
		return "Sessions"
	default:
		return "HostReady"
	}
}

// waitHostReady polls paperboatd's status until the host answers or readyWait passes. Like the old waitDaemonReady,
// a status that cannot be read is retried; the last one read names what failed.
func waitHostReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readyWait)
	defer cancel()
	ticker := time.NewTicker(readyPoll)
	defer ticker.Stop()
	field := "HostRunning"
	for {
		status, err := AdminStatus(ctx)
		if err == nil {
			if status.HostReady {
				return nil
			}
			field = failingField(status)
		}
		select {
		case <-ctx.Done():
			return &ServiceDegraded{Field: field}
		case <-ticker.C:
		}
	}
}

// reportHostReady waits for the host; with --json a host that stays down is also reported as completed:false.
func reportHostReady(ctx context.Context, cmd *cobra.Command, action string) error {
	err := waitHostReady(ctx)
	var degraded *ServiceDegraded
	if jsonOutput, _ := cmd.Flags().GetBool("json"); jsonOutput && errors.As(err, &degraded) {
		_ = writeDaemonCommandResult(cmd, map[string]any{"service": daemonServiceName, "action": action, "completed": false, "degraded": degraded.Field}, "")
	}
	return err
}

func serviceOpCommand(action, short string, op adminapi.Op, message string, waitReady bool) *cobra.Command {
	cmd := &cobra.Command{Use: action, Short: short, Args: commandArgs(cobra.NoArgs)}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), serviceTimeout)
		defer cancel()
		if _, err := adminDo(ctx, adminapi.Request{Op: op}); err != nil {
			return err
		}
		if waitReady {
			if err := reportHostReady(ctx, cmd, action); err != nil {
				return err
			}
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
			message := "the Paperboat service is not running on this computer; start it with `" + adminclient.StartCommand + "`"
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

// OwnerStoppedStatus is what `pb daemon status` and `pb doctor` print for a machine its owner took offline.
const OwnerStoppedStatus = "offline (stopped by owner)"

// StatusSentence is the one-line state of paperboatd's answer.
func StatusSentence(status adminapi.Status) string {
	switch {
	case !status.Online:
		return OwnerStoppedStatus + "; run `pb daemon start` to bring this machine back online"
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
