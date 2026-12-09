package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func updateCommand() *cobra.Command {
	command := &cobra.Command{Use: "update", Short: "Update pb from the signed Paperboat release", Args: commandArgs(cobra.NoArgs), RunE: actionUpdate}
	command.Flags().Bool("json", false, "print JSON")
	command.Flags().BoolP("yes", "y", false, "install without asking")
	command.Flags().Bool("force", false, "install now, allowing interruption of work that cannot be preserved; with --from, also a build that is not newer or, on Windows, not signed")
	command.Flags().String("from", "", "install a pb build from a local file (needs an administrator; Linux/macOS trust it by root ownership, Windows also checks its signature)")
	check := &cobra.Command{Use: "check", Short: "Check the signed Paperboat release without installing it", Args: commandArgs(cobra.NoArgs), RunE: actionUpdateCheck}
	check.Flags().Bool("json", false, "print JSON")
	status := &cobra.Command{Use: "status", Short: "Show installed Paperboat update state", Args: commandArgs(cobra.NoArgs), RunE: actionUpdateStatus}
	status.Flags().Bool("json", false, "print JSON")
	command.AddCommand(check, status, updateSettingsCommand(), updateBundleCommand())
	return command
}

type updateCheckResult struct {
	InstalledVersion string `json:"installed_version"`
	LatestVersion    string `json:"latest_version"`
	UpdateAvailable  bool   `json:"update_available"`
	Verified         bool   `json:"verified"`
}

const updateDaemonSnapshotTimeout = 2 * time.Second

// readLocalDaemonSnapshot is deliberately a direct read-only probe. Update
// status must report whether the authenticated daemon is actually present; it
// must not use localDaemonSnapshot, whose recovery path can install and start
// a daemon as a side effect.
func readLocalDaemonSnapshot(ctx context.Context) (localapi.Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return localapi.Snapshot{}, err
	}
	client, err := localapi.NewClient(paths.SocketPath, updateDaemonSnapshotTimeout)
	if err != nil {
		return localapi.Snapshot{}, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, updateDaemonSnapshotTimeout)
	defer cancel()
	return client.Snapshot(probeCtx)
}

func actionUpdateCheck(command *cobra.Command, _ []string) error {
	// During an activation the check cannot decide eligibility (hostd does not answer): wait for it to finish first.
	if err := waitForActivation(command, command.Context()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(command.Context(), 30*time.Second)
	defer cancel()
	client, err := newUpdateControlClient(ctx, 30*time.Second)
	if err != nil {
		return err
	}
	latest, err := checkSignedRelease(ctx, client)
	if err == nil {
		available, err := signedUpdateAvailable(buildinfo.Version, latest)
		if err != nil {
			return fmt.Errorf("validate signed update version: %w", err)
		}
		return writeUpdateCheckResult(command, latest, available)
	}
	return updateControlFailure("check with the Paperboat updater", err)
}

// updaterRestarting reports an updater that dropped the request or does not answer while its socket exists: it
// restarts after an activation. A refusal it answered, or a denied peer, is a real answer.
func updaterRestarting(ctx context.Context, err error) bool {
	var remote *updated.ControlError
	if errors.As(err, &remote) || errors.Is(err, updated.ErrControlDenied) {
		return false
	}
	return errors.Is(err, updated.ErrUnavailable) || !updaterNotInstalled(ctx)
}

// checkSignedRelease asks the updater for the signed release. Without a reachable updater (an install that was never
// paired, or was signed out, has none) it reads the same signed public TUF metadata itself: checking needs no sign-in
// (prior art: `tailscale update` works logged out, ~/ref/tailscale/clientupdate/clientupdate.go).
func checkSignedRelease(ctx context.Context, client *updated.Client) (string, error) {
	response, err := client.Check(ctx)
	if errors.Is(err, updated.ErrUnavailable) {
		return updateDependenciesOf(ctx).releaseVersion(ctx)
	}
	if err != nil && updaterRestarting(ctx, err) {
		return "", commandRejection{reason: commandRejectUpdaterRestarting}
	}
	return response.Version, err
}

// updaterNotInstalled reports that the updater's control socket does not exist, as on an install that was never paired;
// a socket that exists but does not answer is an updater restarting, which an install must not go around.
func updaterNotInstalled(ctx context.Context) bool {
	socket, err := updateDependenciesOf(ctx).socket()
	if err != nil {
		return false
	}
	_, err = os.Lstat(socket)
	return errors.Is(err, os.ErrNotExist)
}

func writeUpdateCheckResult(command *cobra.Command, latest string, available bool) error {
	result := updateCheckResult{InstalledVersion: buildinfo.Version, LatestVersion: latest, UpdateAvailable: available, Verified: true}
	jsonOutput, _ := command.Flags().GetBool("json")
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": result})
	}
	if result.UpdateAvailable {
		fmt.Fprintf(command.OutOrStdout(), "Paperboat %s is available; installed version is %s.\n", result.LatestVersion, buildinfo.Version)
	} else {
		fmt.Fprintf(command.OutOrStdout(), "pb %s is up to date.\n", buildinfo.Version)
	}
	return nil
}

func signedUpdateAvailable(installed, latest string) (bool, error) {
	if latest == "" {
		return false, nil
	}
	comparison, err := selfupdate.CompareVersions(latest, installed)
	if err != nil {
		return false, err
	}
	return comparison > 0, nil
}

func updateInputIsTerminal(command *cobra.Command) bool {
	input, ok := command.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(input.Fd()))
}

func actionUpdate(command *cobra.Command, _ []string) error {
	// The signed release is paperboatd's job (rootupdate): plain `pb update` asks it to install now, --from names a
	// local release file for it to verify and install.
	if err := refuseInvalidGivenServer(command); err != nil {
		return err
	}
	if from, _ := command.Flags().GetString("from"); from != "" {
		return adminUpdateFrom(command, from)
	}
	return adminUpdate(command, adminapi.OpUpdateNow, 17*time.Minute+30*time.Second)
}

// activationFinishingText says what a pending activation is doing and roughly when it ends. Without a
// recorded deadline the signed stability window bounds it (releasepolicy StabilityWindowSeconds, 600).
func activationFinishingText(deadline, now time.Time) string {
	text := "installed, verifying the new version"
	if deadline.IsZero() {
		return text + " (up to 10 minutes)"
	}
	text += " until " + deadline.Local().Format("15:04")
	left := deadline.Sub(now)
	if left <= time.Minute {
		return text + " (about a minute left)"
	}
	return fmt.Sprintf("%s (about %d minutes left)", text, int((left+time.Minute-1)/time.Minute))
}

func updateJSON(command *cobra.Command) bool {
	jsonOutput, _ := command.Flags().GetBool("json")
	return jsonOutput
}

func newUpdateControlClient(ctx context.Context, timeout time.Duration) (*updated.Client, error) {
	socket, err := updateDependenciesOf(ctx).socket()
	if err != nil {
		return nil, fmt.Errorf("resolve the current user's updater: %w", err)
	}
	return updated.NewClient(socket, timeout)
}

func updatedControlSocket() (string, error) {
	layout, err := service.DefaultLayout(runtime.GOOS)
	return layout.UpdaterSocket, err
}

type failedUpdate struct {
	Version      string    `json:"version"`
	Step         string    `json:"step,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	RolledBackAt time.Time `json:"rolled_back_at"`
	// Output is the last lines the failed candidate wrote, so a crash names its cause.
	Output string `json:"output,omitempty"`
}

// lastOutputLine is the candidate's last non-empty output line, bounded for one-line summaries.
func (f *failedUpdate) lastOutputLine() string {
	lines := strings.Split(strings.TrimSpace(f.Output), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if len(line) > 300 {
		line = line[len(line)-300:]
	}
	return line
}

// text says which update was rolled back, where and when (canary 2026-11-26: status said only
// "failed (drain_failed)").
func (f *failedUpdate) text(failure string) string {
	step := failure
	if f.Step != "" {
		step = f.Step + " (" + f.Reason + ")"
	}
	return fmt.Sprintf("Last update to %s failed at %s and was rolled back at %s; run `pb update` to retry.", f.Version, step, f.RolledBackAt.Local().Format(time.RFC3339))
}

// updateHostServiceState runs the doctor's hostd probe within 3 s: "running", "not_running", "unknown" when it could
// not tell, or "" where this computer has no host service socket to check (Windows, no native installation).
var updateHostServiceState = func(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, probe := range doctorHostdProbes() {
		check := probe.Run(ctx)
		switch {
		case ctx.Err() != nil:
			return "unknown" // the 3 s ran out: a hand-over in progress cannot be told from a stopped service
		case check.Status == doctorpkg.StatusPass && check.Summary == hostdAnswersSummary:
			return "running"
		case check.Status == doctorpkg.StatusPass:
			return "" // no host service installed
		case check.Status == doctorpkg.StatusFail:
			return "not_running"
		default:
			return "unknown"
		}
	}
	return ""
}

func updateControlFailure(operation string, err error) error {
	if rejection := (commandRejection{}); errors.As(err, &rejection) {
		return err
	}
	var remote *updated.ControlError
	if errors.As(err, &remote) {
		switch remote.Code {
		case "installation_pending":
			return commandRejection{reason: commandRejectUpdateUnpaired}
		case "custom_installation":
			return commandRejection{reason: commandRejectCustomUpdate}
		case "release_quarantined":
			return commandRejection{reason: commandRejectReleaseQuarantined, cause: err}
		case "activation_pending":
			return commandRejection{reason: commandRejectUpdateBusy, cause: err}
		}
	}
	if errors.As(err, &remote) && openConnectionsRefusal(remote) {
		return updateOpenConnectionsRefusal{message: remote.Message}
	}
	return fmt.Errorf("%s: %w", operation, err)
}

// updateOpenConnectionsRefusal is an update refused because SSH connections or access forwards are
// open. Nothing was changed; the message says how many are open and that --force ends them.
type updateOpenConnectionsRefusal struct{ message string }

func (e updateOpenConnectionsRefusal) Error() string { return e.message }

// openConnectionsRefusal reports an update the updater refused because SSH connections or access
// forwards are open; its message already says how many and what to do.
func openConnectionsRefusal(failure *updated.ControlError) bool {
	return failure != nil && failure.Code == "active_terminal_sessions" && strings.HasPrefix(failure.Message, "Paperboat is busy:")
}
