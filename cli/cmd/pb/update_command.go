package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func updateCommand() *cobra.Command {
	command := &cobra.Command{Use: "update", Short: "Update pb to the version your server runs", Args: commandArgs(cobra.NoArgs), RunE: actionUpdate}
	command.Flags().Bool("json", false, "print JSON")
	command.Flags().Bool("force", false, "with --from, also install a release or build that is not newer or, on Windows, an unsigned build (no effect without --from)")
	command.Flags().String("from", "", "install from a local file (needs an administrator): an official .pb-update bundle (verified by its signed proof), or a pb build (Linux/macOS trust it by root ownership, Windows also checks its signature)")
	command.Flags().Bool("to-server-version", false, "go to the version your server runs, also when it is older than this one (asks first)")
	command.Flags().Bool("yes", false, "with --to-server-version, do not ask before going to an older version")
	check := &cobra.Command{Use: "check", Short: "Check which version your server runs, without installing it", Args: commandArgs(cobra.NoArgs), RunE: actionUpdateCheck}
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

// actionUpdateCheck asks the server for its version and reads the signed release metadata itself, as rootupdate does: checking needs no service, updater
// or sign-in (prior art: `tailscale update` works logged out, ~/ref/tailscale/clientupdate/clientupdate.go).
func actionUpdateCheck(command *cobra.Command, _ []string) error {
	ctx, cancel := context.WithTimeout(command.Context(), 30*time.Second)
	defer cancel()
	latest, err := updateDependenciesOf(ctx).releaseVersion(ctx)
	if err != nil {
		return releaseCheckError(err)
	}
	available, err := signedUpdateAvailable(buildinfo.Version, latest)
	if err != nil {
		return fmt.Errorf("validate signed update version: %w", err)
	}
	return writeUpdateCheckResult(command, latest, available)
}

func writeUpdateCheckResult(command *cobra.Command, latest string, available bool) error {
	result := updateCheckResult{InstalledVersion: buildinfo.Version, LatestVersion: latest, UpdateAvailable: available, Verified: latest != ""}
	jsonOutput, _ := command.Flags().GetBool("json")
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": result})
	}
	switch comparison, _ := selfupdate.CompareVersions(cmp.Or(latest, buildinfo.Version), buildinfo.Version); {
	case latest == "":
		fmt.Fprintln(command.OutOrStdout(), updateOutcome{Result: "no_version", From: buildinfo.Version}.sentence())
	case comparison < 0:
		fmt.Fprintln(command.OutOrStdout(), updateOutcome{Result: "newer", From: buildinfo.Version, To: latest}.sentence())
	case result.UpdateAvailable:
		fmt.Fprintf(command.OutOrStdout(), "Paperboat %s is available; installed version is %s.\n", result.LatestVersion, buildinfo.Version)
	default:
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
	// The signed release is paperboatd's job (rootupdate): plain `pb update` asks it to go up to the server's version now,
	// --to-server-version also down to it, --from names a local release file for it to verify and install.
	if err := refuseInvalidGivenServer(command); err != nil {
		return err
	}
	from, _ := command.Flags().GetString("from")
	toServer, _ := command.Flags().GetBool("to-server-version")
	yes, _ := command.Flags().GetBool("yes")
	switch {
	case from != "" && toServer:
		return localArgumentError("choose either --from or --to-server-version")
	case yes && !toServer:
		return localArgumentError("--yes goes with --to-server-version; pb update asks nothing without it")
	case from != "":
		return adminUpdateFrom(command, from)
	case toServer:
		return actionToServerVersion(command)
	}
	return adminUpdate(command)
}

// activationFinishingText says what a pending activation is doing and roughly when it ends: paperboatd records the
// deadline once the new version starts confirming (rootupdate Pending.Deadline); before that it is restarting.
func activationFinishingText(deadline, now time.Time) string {
	text := "installed, verifying the new version"
	if deadline.IsZero() {
		return text + " (starting it)"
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
