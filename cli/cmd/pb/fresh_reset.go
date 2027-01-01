package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/spf13/cobra"
)

type freshResetCleanupError struct{ err error }

// errFreshResetStateRetained marks a reset that failed before user state was removed (paperboatd answered state_kept).
var errFreshResetStateRetained = errors.New("user state was retained")

func (e freshResetCleanupError) Error() string {
	message := "Paperboat fresh enrollment reset was incomplete."
	var service *adminapi.Error
	if steps := uninstallFailureStepNames(e.err); len(steps) > 0 {
		message += " Failed: " + strings.Join(steps, ", ") + "." + purgeIncompleteDetail(e.err)
	} else if errors.As(e.err, &service) {
		message += " The Paperboat service answered: " + service.Error() + "."
	}
	// Credentials and state are kept exactly when the reset failed before the wipe; a later failed step, such as
	// starting the service again, happens after they are gone.
	if errors.Is(e.err, errFreshResetStateRetained) {
		return message + " Credentials and state were retained so a retry can find them; retry the installer."
	}
	return message + " Retry the installer."
}
func (e freshResetCleanupError) Unwrap() error { return e.err }

func freshEnrollmentResetCommand() *cobra.Command {
	command := &cobra.Command{
		Use:           "reset",
		Short:         "Remove the current Paperboat setup before fresh enrollment",
		Args:          commandArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(command *cobra.Command, _ []string) error {
			// Before the confirmation and the wipe: the re-pair at the end would refuse.
			if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
				return err
			}
			hostname, err := os.Hostname()
			if err != nil || strings.TrimSpace(hostname) == "" {
				return errors.New("could not resolve this machine hostname")
			}
			if err := confirmRemoval(command, "Reset Paperboat on this computer?", "pb reset"); err != nil {
				return err
			}
			tokenFile, _ := command.Flags().GetString("enrollment-token-file")
			var token string
			if tokenFile != "" {
				token, err = bootstrap.ReadEnrollmentTokenFile(tokenFile)
				if err != nil {
					return localArgumentError("pb reset cannot use the enrollment token file: it must be an absolute path without repeated slashes, a regular file (no links) of your own that other accounts cannot change (owner-only ACL on Windows), at most 512 bytes, holding the token")
				}
			}
			stateRoot, _ := command.Flags().GetString("state-root")
			if stateRoot == "" {
				stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
				if err != nil {
					return err
				}
			}
			resume := false
			if token != "" {
				resume, err = bootstrap.ResumeMatchesEnrollmentToken(stateRoot, token)
				if err != nil {
					return fmt.Errorf("classify fresh enrollment retry: %w", err)
				}
			}
			asJSON, _ := command.Flags().GetBool("json")
			if resume {
				executable, err := installDependenciesOf(command.Context()).freshExecutable()
				if err != nil {
					return fmt.Errorf("resolve existing enrollment executable: %w", err)
				}
				result := map[string]any{"reset": false, "resume": true, "executable": executable, "hostname": hostname, "inbox_preserved": true}
				if asJSON {
					return writeCLIJSON(command.OutOrStdout(), result)
				}
				_, err = fmt.Fprintln(command.OutOrStdout(), "Matching enrollment recovery was preserved.")
				return err
			}
			executable, source, err := installsource.Current()
			if err != nil {
				return fmt.Errorf("verify reset CLI before cleanup: %w", err)
			}
			// Make-before-break: the old machine record stays until pb pair has a working new machine,
			// which then replaces it (ReplaceUserMachine). A reset that fails leaves the record and sign-in.
			replaced, err := installDependenciesOf(command.Context()).rememberReplaced()
			if err != nil {
				return machineReplacementError{step: replaceStepRemember, cause: err}
			}
			preserved, _ := freshResetPreserved(command) // an unproven Inbox fails the cleanup itself
			foreign := foreignPathsOf(command, preserved)
			outOfReach := signInsOutOfReach(command) // asked before the wipe takes the profile that says so
			if err := installDependenciesOf(command.Context()).freshCleanup(command); err != nil {
				return err
			}
			signInNote, err := removeSavedSignIns(outOfReach)
			if err != nil { // the reset itself is done
				signInNote = fmt.Sprintf("Your saved Paperboat sign-in could not be removed (%v). Remove the entries named \"paperboat\" from your keychain or keyring.", err)
			}
			if err := source.Verify(executable); err != nil {
				return machineReplacementError{step: replaceStepVerifyCLI, cause: err}
			}
			result := map[string]any{"reset": true, "resume": false, "executable": executable, "hostname": hostname, "inbox_preserved": true}
			foreign = stillPresent(foreign)
			if len(foreign) > 0 {
				result["left_in_place"] = foreign
			}
			if signInNote != "" {
				result["notes"] = []string{signInNote}
			}
			if replaced != "" {
				result["replaces_machine_id"] = replaced
			}
			if asJSON {
				return writeCLIJSON(command.OutOrStdout(), result)
			}
			if _, err = fmt.Fprintln(command.OutOrStdout(), "Paperboat setup was removed. The Paperboat Inbox was preserved."); err != nil {
				return err
			}
			printForeignPaths(command.OutOrStdout(), foreign)
			if signInNote != "" {
				fmt.Fprintln(command.OutOrStdout(), signInNote)
			}
			if tokenFile == "" {
				return nil
			}
			// A token was given: add this computer again with it (the installer runs --json and pairs itself).
			// user-console: the pairing runs in the user's own terminal, like the reset.
			pair := exec.CommandContext(command.Context(), executable, "pair", "--enrollment-token-file", tokenFile)
			pair.Stdin, pair.Stdout, pair.Stderr = os.Stdin, command.OutOrStdout(), command.ErrOrStderr()
			return pair.Run()
		},
	}
	command.Flags().BoolP("yes", "y", false, "reset without asking")
	command.Flags().String("enrollment-token-file", "", "optional absolute owner-only enrollment token file; the computer is added again with it after the reset")
	command.Flags().String("state-root", "", "runtime state directory that holds an unfinished enrollment to resume")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// rememberReplacedMachine notes, before anything is removed, which machine record the next pairing of this
// computer replaces; the note survives the wipe (freshEnrollmentPreserved) and keeps the records earlier
// resets and failed pairings left behind. It returns that ID, or "" when this computer has no record
// (never added, or a note from an earlier failed reset is kept as it is).
func rememberReplacedMachine() (string, error) {
	machineID, err := configuredMachineID()
	if err != nil || machineID == "" {
		return "", nil
	}
	return machineID, bootstrap.SaveReplacement(machineID, false, time.Now())
}

func replaceUserMachine(c *command.Context, replacementID, retiredID string) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	return client.ReplaceUserMachine(c.Context, replacementID, retiredID)
}

// finishMachineReplacement is the cutover of a reset (make-before-break): pairing calls it only after the
// new machine is verified (signed configuration fetched, daemon bound), and only then are the records this
// computer left behind removed. The server moves the old local address and name to the new machine in the
// same transaction; the newest record goes first, so the oldest one's address and name are the ones kept.
func finishMachineReplacement(c *command.Context, machineID string) error {
	left := bootstrap.LoadReplacements(time.Now())
	for index := len(left) - 1; index >= 0; index-- {
		retired := left[index].MachineID
		if retired == machineID {
			continue
		}
		if err := installDependenciesOf(c.Context).replaceMachine(c, machineID, retired); err != nil {
			return machineReplacementError{step: replaceStepCutover, retiredID: retired, cause: err}
		}
	}
	// A note left behind only makes the next pairing ask again, which is a no-op.
	_ = bootstrap.ClearReplacement()
	return nil
}

// pairingFailed runs when a pairing ended in failure. before and after are this computer's machine record
// before and after the attempt: a record that appeared was accepted by the server, but its local
// installation did not finish. It is noted as unfinished, and it takes over the unfinished records of
// earlier attempts right away (it holds a session of the account), so a computer whose pairing keeps
// failing has one record in the account, not one per attempt. Records that worked stay until a pairing
// succeeds (finishMachineReplacement). Failures here are ignored: the note keeps every record for the
// next pairing, and the pairing's own error is the one to report.
func pairingFailed(c *command.Context, before, after string) {
	if before != "" || after == "" {
		return
	}
	now := time.Now()
	left := bootstrap.LoadReplacements(now)
	for index := len(left) - 1; index >= 0; index-- {
		if retired := left[index].MachineID; left[index].Unfinished && retired != after && installDependenciesOf(c.Context).replaceMachine(c, after, retired) == nil {
			_ = bootstrap.ForgetReplacement(retired, now)
		}
	}
	_ = bootstrap.SaveReplacement(after, true, now)
}

type replaceStep int

const (
	replaceStepRemember replaceStep = iota + 1
	replaceStepVerifyCLI
	replaceStepCutover
)

// machineReplacementError names the reset or pairing step that failed and what is left, so a failed
// reset never ends in "could not finish the command".
type machineReplacementError struct {
	step      replaceStep
	retiredID string
	cause     error
}

func (e machineReplacementError) Unwrap() error { return e.cause }
func (e machineReplacementError) Error() string {
	switch e.step {
	case replaceStepRemember:
		return "pb reset could not save which machine record the new pairing replaces, so nothing was removed. Check that your user configuration directory is writable, then run the installer again."
	case replaceStepVerifyCLI:
		return "pb reset removed the local setup, but the pb executable it runs from changed during cleanup. The old machine record and its address are kept; run the installer again to pair."
	}
	var apiErr *api.APIError
	if errors.As(e.cause, &apiErr) {
		switch apiErr.Code {
		case "user_machine_already_replaced":
			return "Another machine already replaced " + e.retiredID + ". This machine is paired and working; see `pb ls`."
		case "user_machine_replace_team_mismatch":
			return "This machine is paired and working. The old machine record " + e.retiredID + " belongs to a different team or account, so it was left as it is; see `pb ls`."
		}
	}
	if apiErr != nil && apiErr.Code != "" { // the server answered: its code says why, and a connection check would not help
		return "This machine is paired and working, but the old record " + e.retiredID + " could not be removed. Remove it under Machines in the console."
	}
	return "This machine is paired and working, but the old record " + e.retiredID + " could not be removed. Check your connection, then remove it under Machines in the console."
}

// freshResetPreserved is the Inbox and everything else a reset keeps.
func freshResetPreserved(command *cobra.Command) ([]string, error) {
	preserved, err := uninstallInboxPaths(command)
	if executable, executableErr := os.Executable(); executableErr == nil {
		preserved = append(preserved, executable)
	}
	return append(preserved, freshEnrollmentPreserved(command)...), err
}

// resetAdminDo sends the reset, starting a stopped paperboatd unit first as pb doctor --repair does; a variable for
// tests.
var resetAdminDo = daemoncmd.AdminDoStarting

// neverInstalled reports no Paperboat state on this computer at all (statedir.Base absent); a var for tests.
var neverInstalled = func() bool {
	_, err := os.Lstat(statedir.Base())
	return errors.Is(err, os.ErrNotExist)
}

// runFreshEnrollmentCleanup asks paperboatd to reset: it stops the host child, wipes user/ (keeps the install
// record) and starts it again. The CLI deletes nothing itself. Another account gets the
// other-account sentence; a service that is not running is said plainly. Only a failure before the wipe keeps the
// retained-state marker.
func runFreshEnrollmentCleanup(command *cobra.Command) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(command.Context()), daemoncmd.ServiceElevationTimeout()+5*time.Minute)
	defer cancel()
	_, err := resetAdminDo(ctx, adminapi.Request{Op: adminapi.OpReset})
	if errors.Is(err, adminapi.ErrUnavailable) && hostruntimecmd.NoSystemd() && !neverInstalled() {
		// A container without an init has no service until something starts it (recipePair): a pairing that failed
		// before `pb daemon --foreground` was told to reset, and the reset said only that nothing runs.
		configPath, _ := command.Flags().GetString("config")
		if err = startContainerSupervisor(ctx, configPath); err == nil {
			_, err = resetAdminDo(ctx, adminapi.Request{Op: adminapi.OpReset})
		}
	}
	var service *adminapi.Error
	var refusal *adminclient.Refusal
	var rerun adminclient.RerunExit
	switch {
	case err == nil || errors.As(err, &rerun):
		return err
	case errors.Is(err, hostinstall.ErrNotInstalled) && neverInstalled():
		// A computer Paperboat was never installed on has no setup to clear: the installer's pair runs reset before
		// pb install. State left without a service (an interrupted uninstall) still fails here, so it is never reused.
		return nil
	case errors.As(err, &service): // the reset's own failure; adminclient.Do wraps every service answer in a Refusal
		if errors.Is(err, adminapi.ErrStateKept) {
			err = errors.Join(errFreshResetStateRetained, err)
		}
	case errors.As(err, &refusal):
		return err
	}
	return freshResetCleanupError{err: err}
}

// freshEnrollmentPreserved is what reset keeps until the new pairing works: the note naming the record it
// replaces, and the local diagnostics, so a failure after the wipe can still be investigated.
func freshEnrollmentPreserved(command *cobra.Command) []string {
	var paths []string
	if path, err := bootstrap.ReplacementPath(); err == nil {
		paths = append(paths, path)
	}
	if path, err := processDiagnosticsDirectory(command.Context(), command); err == nil {
		paths = append(paths, path)
	}
	return paths
}
