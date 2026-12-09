package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type updateResult struct {
	PreviousVersion   string `json:"previous_version"`
	Version           string `json:"version"`
	CLIUpdated        bool   `json:"cli_updated"`
	RuntimeUpdated    bool   `json:"runtime_updated"`
	ActivationPending bool   `json:"activation_pending,omitempty"`
	// HealthDeadline: when the pending activation's health check ends, if the updater knows it.
	HealthDeadline time.Time `json:"health_deadline,omitempty"`
}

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
	command.Flags().String("approve", "", "install the exact downloaded candidate ID after reviewing it")
	download := &cobra.Command{Use: "download", Short: "Download and verify an update without installing it", Args: commandArgs(cobra.NoArgs), RunE: actionUpdateDownload}
	download.Flags().Bool("json", false, "print JSON")
	command.AddCommand(check, status, download, updateSettingsCommand(), updateBundleCommand())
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

func daemonSnapshotAvailable(snapshot localapi.Snapshot) bool {
	return snapshot.DaemonVersion != "" && (snapshot.DaemonState == "ready" || snapshot.DaemonState == "degraded")
}

func actionUpdateDownload(command *cobra.Command, _ []string) error {
	// The wait comes before the work deadline starts: an activation may take most of its 10 minutes.
	if err := waitForActivation(command, command.Context()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(command.Context(), 15*time.Minute)
	defer cancel()
	client, err := newUpdateControlClient(ctx, 15*time.Minute)
	if err != nil {
		return err
	}
	response, err := updateWithProgress(command, ctx, client.Download)
	if err != nil {
		return updateControlFailure("download signed update", err)
	}
	return writeDownloadedUpdate(command, response)
}

func writePreparedUpdate(command *cobra.Command, candidate *workerupdate.PreparedCandidate) {
	fmt.Fprintf(command.OutOrStdout(), "Downloaded Paperboat %s (%s/%s, %d bytes).\nSHA256: %s\n", candidate.Version, candidate.Platform, candidate.Architecture, candidate.Length, candidate.SHA256)
	fmt.Fprintf(command.OutOrStdout(), "Review this update, then install with:\n  pb update --approve %s\n", candidate.ID)
	if candidate.OwnerMaintenance {
		fmt.Fprintln(command.OutOrStdout(), "This update replaces the process owner. Installation waits for protected sessions to close. Use --force only to permit interruption.")
	} else {
		fmt.Fprintln(command.OutOrStdout(), "Installation briefly interrupts active connections. Running shells and commands stay alive while clients reconnect.")
	}
}

// updateNeedsPrompt reports whether `pb update` asks before installing: only in a terminal, without --yes, --force or
// --json (like `tailscale update`, an unattended run proceeds).
func updateNeedsPrompt(command *cobra.Command, ctx context.Context, force bool) bool {
	yes, _ := command.Flags().GetBool("yes")
	return !force && !yes && !updateJSON(command) && updateDependenciesOf(ctx).inputIsTerminal(command)
}

// askUpdateInstall asks with the default Yes: an empty answer installs.
func askUpdateInstall(command *cobra.Command, version string) (bool, error) {
	fmt.Fprintf(command.OutOrStdout(), "Install Paperboat %s now? [Y/n] ", version)
	answer, err := bufio.NewReader(io.LimitReader(command.InOrStdin(), 128)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read update approval: %w", err)
	}
	answer = strings.TrimSpace(strings.ToLower(answer))
	return answer == "" || answer == "y" || answer == "yes", nil
}

// updatePendingEnrollmentInstall installs the signed release when it is newer than this build; the check is the same
// signed metadata read `pb update check` makes. It follows the rules of a downloaded candidate: a terminal asks first
// (default Yes), unattended, --json and --yes runs proceed. The bundle is bound to the version checked here.
func updatePendingEnrollmentInstall(command *cobra.Command, ctx context.Context, client *updated.Client, force bool) error {
	latest, err := checkSignedRelease(ctx, client)
	if err != nil {
		return updateControlFailure("check with the Paperboat updater", err)
	}
	available, err := signedUpdateAvailable(buildinfo.Version, latest)
	if err != nil {
		return fmt.Errorf("validate signed update version: %w", err)
	}
	if !available {
		return writeDownloadedUpdate(command, updated.ControlResponse{})
	}
	if updateNeedsPrompt(command, ctx, force) {
		approved, err := askUpdateInstall(command, latest)
		if err != nil {
			return err
		}
		if !approved {
			fmt.Fprintln(command.OutOrStdout(), "The update was not installed.")
			return nil
		}
	}
	return installOfficialBundle(command, ctx, force, latest)
}

func writeDownloadedUpdate(command *cobra.Command, response updated.ControlResponse) error {
	if updateJSON(command) {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": response})
	}
	if response.Candidate != nil {
		writePreparedUpdate(command, response.Candidate)
	} else {
		fmt.Fprintln(command.OutOrStdout(), "Paperboat is up to date.")
	}
	return nil
}

func updateInputIsTerminal(command *cobra.Command) bool {
	input, ok := command.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(input.Fd()))
}

// updateApprovalIDPattern is the shape of a candidate ID: the updater refuses anything else, and the user is told so before
// any request is made.
var updateApprovalIDPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func actionUpdate(command *cobra.Command, _ []string) error {
	// The signed release is paperboatd's job (rootupdate): plain `pb update` asks for it now and --from names a local
	// release file for it to verify and install. --approve keeps its own path. TODO(l9-p7): fold --approve in.
	if err := refuseInvalidGivenServer(command); err != nil {
		return err
	}
	from, _ := command.Flags().GetString("from")
	approval, _ := command.Flags().GetString("approve")
	switch {
	case from != "" && approval != "":
		return commandRejection{reason: commandRejectUpdateFlags}
	case from != "":
		return adminUpdateFrom(command, from)
	case approval == "":
		return adminUpdate(command, adminapi.OpUpdateNow, 17*time.Minute+30*time.Second)
	}
	if err := refuseInvalidGivenServer(command); err != nil {
		return err
	}
	force, _ := command.Flags().GetBool("force")
	approvalID := approval
	if approvalID != "" && !updateApprovalIDPattern.MatchString(approvalID) {
		return commandRejection{reason: commandRejectUpdateApprovalID}
	}
	if activating, response := updateActivating(command.Context()); activating {
		// A rerun (an interrupted `pb update`) of the activation in its stability window gets that activation's result;
		// an explicit approval or a failing activation is refused at once. Any other update waits for it below.
		if approvalID == "" {
			if result, same := sameActivationResult(command.Context()); same {
				return writeUpdateResult(command, result, result.Version)
			}
		}
		if approvalID != "" || response.ActivationFailure != "" || response.Transaction.Failure != "" {
			return activationRefusal(response, hostdproto.ErrMaintenanceBusy)
		}
	}
	// The wait comes before the work deadline starts: an activation may take most of its 10 minutes.
	if err := waitForActivation(command, command.Context()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(command.Context(), 15*time.Minute)
	defer cancel()
	client, err := newUpdateControlClient(ctx, 15*time.Minute)
	if err != nil {
		return err
	}
	targetVersion := ""
	if approvalID == "" {
		response, err := updateWithProgress(command, ctx, client.Download)
		if err != nil {
			var controlErr *updated.ControlError
			if force && errors.As(err, &controlErr) && controlErr.Code == "custom_installation" {
				return installOfficialBundle(command, ctx, true, "")
			}
			// Updating is fetching the signed public release, not an account feature: an install whose enrollment is still
			// pending cannot take the updater's prepared update (it would replace the slot the enrollment commit verifies),
			// so it installs the same signed bundle through the supplied-install transaction, which keeps the enrollment
			// pending and re-points it at the new slot.
			if errors.As(err, &controlErr) && controlErr.Code == "installation_pending" || errors.Is(err, updated.ErrUnavailable) && updaterNotInstalled(ctx) {
				return updatePendingEnrollmentInstall(command, ctx, client, force)
			}
			return updateControlFailure("download signed update", err)
		}
		if response.Candidate == nil {
			return writeDownloadedUpdate(command, response)
		}
		if updateNeedsPrompt(command, ctx, force) {
			writePreparedUpdate(command, response.Candidate)
			approved, err := askUpdateInstall(command, response.Candidate.Version)
			if err != nil {
				return err
			}
			if !approved {
				fmt.Fprintln(command.OutOrStdout(), "Update remains downloaded; installation was not requested.")
				return nil
			}
		}
		approvalID, targetVersion = response.Candidate.ID, response.Candidate.Version
	}
	if refusal := refuseSignedUpdateWhileConnectionsOpen(ctx, runtime.GOOS, force); refusal != nil {
		return refusal
	}
	response, err := updateWithProgress(command, ctx, func(ctx context.Context) (updated.ControlResponse, error) {
		return client.Install(ctx, approvalID, force)
	})
	if err != nil {
		return withQuarantinedVersion(updateControlFailure("install approved update", err), targetVersion)
	}
	var snapshot *localapi.Snapshot
	if response.Updated && !response.Pending {
		if value, err := updateDependenciesOf(ctx).daemonSnapshot(ctx); err == nil {
			snapshot = &value
		}
	}
	return writeUpdateResult(command, updateCommandResult(buildinfo.Version, response, snapshot), response.Version)
}

// refuseSignedUpdateWhileConnectionsOpen is the Windows counterpart of the Unix updater's own refusal: replacing the
// daemon ends open `pb ssh` connections and access forwards, so a manual update says so first and --force overrides.
// Unix refuses inside the updater service, which the Windows service (a different account) cannot ask for the user's
// connections; an automatic Windows update is checked by the updater service itself (updated.refuseWhileConnectionsAreOpen),
// and a probe that cannot answer proceeds in both and is recorded (liveconnections.RecordUnconfirmed).
func refuseSignedUpdateWhileConnectionsOpen(ctx context.Context, goos string, force bool) error {
	if goos != "windows" || force {
		return nil
	}
	return updateOpenConnectionsFromFile(ctx)
}

func updateCommandResult(previousVersion string, response updated.ControlResponse, snapshot *localapi.Snapshot) updateResult {
	completed := response.Updated && !response.Pending
	runtimeUpdated := completed && snapshot != nil && daemonSnapshotAvailable(*snapshot) && snapshot.DaemonVersion == response.Version
	return updateResult{PreviousVersion: previousVersion, Version: response.Version, CLIUpdated: completed, RuntimeUpdated: runtimeUpdated, ActivationPending: response.Pending, HealthDeadline: response.Transaction.HealthDeadline}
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

// updateWithProgress keeps the control protocol single-response and bounded,
// while making the deliberately long health-monitoring hold visible to human
// users. JSON mode remains machine-clean: progress is omitted entirely.
func updateWithProgress(command *cobra.Command, ctx context.Context, update func(context.Context) (updated.ControlResponse, error)) (updated.ControlResponse, error) {
	if update == nil {
		return updated.ControlResponse{}, errors.New("update operation is unavailable")
	}
	if updateJSON(command) {
		return update(ctx)
	}
	endStep := hostruntimecmd.StartWaitStep(command.ErrOrStderr(), "Processing the signed Paperboat update...")
	type result struct {
		response updated.ControlResponse
		err      error
	}
	resultCh := make(chan result, 1)
	go func() {
		response, err := update(ctx)
		resultCh <- result{response: response, err: err}
	}()
	for {
		select {
		case result := <-resultCh:
			endStep(result.err == nil)
			return result.response, result.err
		case <-ctx.Done():
			// The control client closes its connection on cancellation, so its result follows at once; a call
			// that does not is abandoned after the grace instead of holding the CLI past its deadline.
			grace := time.NewTimer(timingsOf(ctx).updateCancelGrace)
			defer grace.Stop()
			defer endStep(false)
			select {
			case finished := <-resultCh:
				return finished.response, errors.Join(finished.err, ctx.Err())
			case <-grace.C:
				return updated.ControlResponse{}, ctx.Err()
			}
		}
	}
}

func updateJSON(command *cobra.Command) bool {
	jsonOutput, _ := command.Flags().GetBool("json")
	return jsonOutput
}

func writeUpdateResult(command *cobra.Command, result updateResult, version string) error {
	jsonOutput, _ := command.Flags().GetBool("json")
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": result})
	}
	if result.ActivationPending {
		fmt.Fprintf(command.OutOrStdout(), "Paperboat %s is %s. Run `pb update status` to confirm completion.\n", version, activationFinishingText(result.HealthDeadline, time.Now()))
		return nil
	}
	if !result.CLIUpdated && !result.RuntimeUpdated {
		fmt.Fprintf(command.OutOrStdout(), "pb %s is already up to date.\n", version)
		return nil
	}
	if result.CLIUpdated && !result.RuntimeUpdated {
		fmt.Fprintf(command.OutOrStdout(), "Updated pb to %s.\n", version)
		return nil
	}
	fmt.Fprintf(command.OutOrStdout(), "Updated Paperboat runtime to %s.\n", version)
	return nil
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

// withQuarantinedVersion names the refused version in a release_quarantined refusal: the CLI knows which candidate it
// asked to install, so the message needs no updater protocol field.
func withQuarantinedVersion(err error, version string) error {
	var rejection commandRejection
	if version == "" || !errors.As(err, &rejection) || rejection.reason != commandRejectReleaseQuarantined {
		return err
	}
	rejection.detail = version
	return rejection
}
