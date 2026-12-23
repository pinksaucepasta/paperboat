package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownedpaths"
	"github.com/pinksaucepasta/paperboat/cli/internal/userpaths"
)

func uninstallCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "uninstall",
		Short: "Completely remove Paperboat from this machine",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			jsonOutput, _ := command.Flags().GetBool("json")
			hostname, err := os.Hostname()
			if err != nil || strings.TrimSpace(hostname) == "" {
				return commandPreparationFailure{step: prepareMachineName, cause: err}
			}
			if err := platformUninstallPreflight(); err != nil {
				return err
			}
			if err := confirmRemoval(command, "Remove Paperboat from this computer?", "pb uninstall"); err != nil {
				return err
			}
			adminclient.AssumeYes() // the elevated re-run must not ask again
			// Fable D15: paperboatd stops both children and stops restarting them (an administrator operation, so
			// the login user's pb re-runs itself with sudo/UAC here); then this root CLI removes the installation.
			// A service that is already down is fine for root.
			if err := stopServiceForUninstall(command.Context()); err != nil {
				return err
			}
			jsonWriter := command.OutOrStdout()
			if jsonOutput {
				command.SetOut(io.Discard)
				command.SetErr(io.Discard)
			}
			endRecord := hostruntimecmd.StartWaitStep(command.ErrOrStderr(), "Removing this computer from your account...")
			serverRecordNotice := removeOwnServerRecord(actionContext(command, nil))
			endRecord(serverRecordNotice == "")
			if serverRecordNotice != "" && !jsonOutput {
				fmt.Fprintln(command.ErrOrStderr(), serverRecordNotice)
			}
			// Root on Linux and macOS removes fixed paths only (the install record's root-owned layout, via
			// hostinstall.Uninstall); what pb made in the login user's home is removed by that user's own process
			// (hostinstall.CleanUserHome, run as the login user). Root never deletes by path in a home directory.
			rootFixedPathsOnly := runtime.GOOS != "windows" && os.Geteuid() == 0
			rootInboxes, inboxErr := uninstallInboxPaths(command)
			if rootFixedPathsOnly {
				rootInboxes, inboxErr = loginUserInboxes(command.Context()), nil
			}
			preservedInboxes := append([]string(nil), rootInboxes...)
			foreign := foreignPathsOf(command, preservedInboxes)
			home, homeErr := os.UserHomeDir()
			// A container whose main process is pb: refuse before anything is removed.
			if err := refuseForegroundDaemonAsPID1(); err != nil {
				return err
			}
			// Before any step: the system runtime step removes the folder the installed pb.exe runs from (Windows).
			helper := stagePlatformUninstallHelper(command.Context())
			defer helper.discardUnlessLaunched()
			productHandoffReady := !platformProductHandoffRequired()
			productStatusPath := ""
			daemonStopConfirmed := false
			runtimePurged := false
			// The steps' own lines go through the running step; the step lines themselves use the real stderr.
			progress, stdout := command.ErrOrStderr(), command.OutOrStdout()
			route := &stepOutput{}
			command.SetOut(route.writer(stdout))
			command.SetErr(route.writer(progress))
			cleanupErr := performUninstallCleanupShowing(command.Context(), progress, route, []uninstallCleanupStep{
				{name: "remove the ENV shell hook", run: func() error {
					if rootFixedPathsOnly {
						return nil
					}
					if homeErr != nil {
						return homeErr
					}
					_, err := envhook.RemoveFromRCFiles(home)
					return err
				}},
				{name: "remove the machine-wide ENV hook", run: func() error {
					userHome := home
					if homeErr != nil || rootFixedPathsOnly {
						userHome = ""
					}
					return removeRecipeEnv(userHome)
				}},
				{name: "resolve Paperboat Inbox preservation", run: func() error { return inboxErr }},
				{name: "stop local daemon", privileged: true, run: func() error {
					// stopServiceForUninstall stopped paperboatd's children (or found the service down). Without systemd
					// paperboatd itself is a `pb daemon --foreground` (pb daemon start, the user supervisor) that OpUninstall
					// leaves running, possibly from a pb hostinstall does not stop: stop it with its group, or it holds the
					// sockets the removal proves free and rewrites its state.
					stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(command.Context()), uninstallStopTimeout)
					defer cancelStop()
					if err := stopForegroundDaemons(stopCtx); err != nil {
						return err
					}
					daemonStopConfirmed = true
					return nil
				}},
				{name: "remove managed OpenSSH configuration", run: func() error {
					if rootFixedPathsOnly {
						return nil
					}
					if homeErr != nil {
						return homeErr
					}
					_, err := managedssh.UninstallOpenSSHConfig(home, uint32(os.Geteuid()))
					return err
				}},
				{name: "remove managed SSH public identity", run: func() error {
					if rootFixedPathsOnly {
						return nil
					}
					if homeErr != nil {
						return homeErr
					}
					return errors.Join(managedssh.UninstallManagedIdentityPublicKey(home, uint32(os.Geteuid())), managedssh.UninstallManagedCertificates(home, uint32(os.Geteuid())))
				}},
				{name: uninstallSystemRuntimeStep, privileged: true, run: func() error {
					err := rootUninstall(command)
					_, homeOnly := err.(*hostinstall.HomeCleanupError) // the runtime is gone: the steps below finish the rest
					if err == nil || homeOnly {
						// Without systemd: the detached user supervisor's definition, and what a unit-less one left. After
						// the purge, which reads the install record this would remove.
						supervisorErr := hostruntimecmd.RemoveUserSupervisor(command.Context())
						runtimePurged = supervisorErr == nil
						err = errors.Join(err, supervisorErr)
					}
					return err
				}},
				{name: "remove installed Paperboat product", privileged: true, run: func() error {
					if !runtimePurged {
						return errors.New("system runtime removal was not confirmed; product removal was skipped")
					}
					if platformRequiresConfirmedDaemonStop() && !daemonStopConfirmed {
						return errors.New("local daemon ownership or termination was not confirmed; product removal was skipped")
					}
					if inboxErr != nil {
						return errors.New("Paperboat Inbox location could not be proven; product removal was skipped")
					}
					if rootFixedPathsOnly { // the SSH locks are in the login user's home: CleanUserHome removed them as that user
						return nil
					}
					productCtx, cancelProduct := context.WithTimeout(context.WithoutCancel(command.Context()), 5*time.Minute)
					defer cancelProduct()
					statusPath, err := removePlatformProductInstallation(productCtx, command, helper, preservedInboxes, command.OutOrStdout())
					if err == nil {
						productStatusPath = statusPath
						productHandoffReady = true
					}
					return err
				}},
				{name: "remove user Paperboat state", run: func() error {
					if inboxErr != nil {
						return errors.New("Paperboat Inbox location could not be proven; state removal was skipped")
					}
					if !productHandoffReady {
						return errors.New("Windows cleanup helper did not start; state removal was skipped so uninstall can be retried safely")
					}
					if platformProductHandoffRequired() {
						// Windows must wait for this executable and its diagnostic
						// handles to close. The protected helper owns user cleanup.
						return nil
					}
					return removeUserStateAfterSystemPurge(daemonStopConfirmed, runtimePurged, func() error {
						if rootFixedPathsOnly {
							return nil // statedir.Base() went with the system runtime
						}
						return purgeUserPaperboatState(command, preservedInboxes)
					})
				}},
			})
			if cleanupErr != nil {
				if !jsonOutput {
					fmt.Fprintln(command.OutOrStdout(), "Paperboat attempted every local removal step. The Paperboat Inbox was preserved.")
				}
				return uninstallCleanupError{err: cleanupErr}
			}
			// A container's pb (/usr/local/bin, or ~/.local/bin in user mode): removed when this user may, else uninstall fails naming it and the
			// root retry, never "completely removed" over it.
			if left := hostruntimecmd.ForegroundBinaryLeft(); left != "" {
				if err := os.Remove(left); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return uninstallCleanupError{err: uninstallStepFailure{name: uninstallSystemRuntimeStep, err: err}}
				}
			}
			settle := inbox.Settle
			if rootFixedPathsOnly {
				settle = inbox.Kept // the login user's own process settled it (CleanUserHome); root only names what stayed
			}
			keptInboxes := settle(preservedInboxes)
			foreign = stillPresent(foreign)
			if jsonOutput {
				result := uninstallJSONResult(hostname)
				if len(keptInboxes) > 0 {
					result["inbox_kept"] = keptInboxes
				}
				if serverRecordNotice != "" {
					result["server_record_removed"] = false
					result["server_record_notice"] = serverRecordNotice
				}
				if len(foreign) > 0 {
					result["left_in_place"] = foreign
				}
				if root, kept := platformKeptOpenSSH(); kept {
					result["openssh_kept"] = true
					result["openssh_path"] = root
				}
				if platformProductHandoffRequired() {
					result["uninstalled"] = false
					result["state"] = "pending"
					result["completion_status_path"] = productStatusPath
				}
				return writeCLIJSON(jsonWriter, result)
			}
			fmt.Fprintln(command.OutOrStdout(), platformUninstallSuccessMessage())
			if root, kept := platformKeptOpenSSH(); kept {
				fmt.Fprintln(command.OutOrStdout(), keptOpenSSHMessage(root))
			}
			for _, inbox := range keptInboxes {
				fmt.Fprintf(command.OutOrStdout(), "Kept your Paperboat Inbox at %s: it holds files you received. Delete it yourself when you no longer need them.\n", inbox)
			}
			printForeignPaths(command.OutOrStdout(), foreign)
			return nil
		},
		SilenceUsage: true, SilenceErrors: true,
	}
	command.Flags().String("state-root", "", "additional Paperboat runtime state directory to remove")
	addYesFlags(command, "remove without asking")
	command.Flags().Bool("json", false, "print JSON")
	command.AddCommand(&cobra.Command{
		// Root's pb uninstall runs this as the login user (serverRecordLoginUser): it prints the kept-record notice, or
		// nothing once the record is gone, and never fails the uninstall.
		Use: serverRecordCommandName, Hidden: true, Args: commandArgs(cobra.NoArgs), SilenceUsage: true, SilenceErrors: true,
		RunE: func(command *cobra.Command, _ []string) error {
			fmt.Fprint(command.OutOrStdout(), removeOwnServerRecord(actionContext(command, nil)))
			return nil
		},
	})
	return command
}

type uninstallCleanupStep struct {
	name string
	run  func() error
	// privileged steps may ask for the administrator password; it is asked before the step's spinner starts.
	privileged bool
}

// uninstallStepLabel is the live step line for a cleanup step: "remove X" shows as "Removing X...".
func uninstallStepLabel(name string) string {
	verb, rest, _ := strings.Cut(name, " ")
	switch verb {
	case "remove":
		verb = "Removing"
	case "stop":
		verb = "Stopping"
	case "resolve":
		verb = "Resolving"
	default:
		if verb != "" {
			verb = strings.ToUpper(verb[:1]) + verb[1:]
		}
	}
	return strings.TrimSpace(verb+" "+rest) + "..."
}

// stepOutput routes a step's own output through the live step: on a terminal each write clears the spinner line
// first, the line prints, and the spinner redraws below it (no text glued onto the spinner line).
type stepOutput struct {
	mu   sync.Mutex
	step *hostruntimecmd.Step
}

func (r *stepOutput) set(step *hostruntimecmd.Step) {
	r.mu.Lock()
	r.step = step
	r.mu.Unlock()
}

func (r *stepOutput) writer(w io.Writer) io.Writer { return stepOutputWriter{r: r, w: w} }

type stepOutputWriter struct {
	r *stepOutput
	w io.Writer
}

func (o stepOutputWriter) Write(p []byte) (int, error) {
	o.r.mu.Lock()
	step := o.r.step
	o.r.mu.Unlock()
	if step == nil {
		return o.w.Write(p)
	}
	return step.Writer(o.w).Write(p)
}

// performUninstallCleanupShowing runs every step as a live step on progress (spinner, then [ok] or [failed]);
// nil progress shows nothing.
// route, when set, carries the steps' own output through the running step; progress must not go through it.
func performUninstallCleanupShowing(ctx context.Context, progress io.Writer, route *stepOutput, steps []uninstallCleanupStep) error {
	var result error
	for _, step := range steps {
		if step.run == nil {
			result = errors.Join(result, uninstallStepFailure{name: step.name, err: errors.New("cleanup is unavailable")})
			continue
		}
		var live *hostruntimecmd.Step
		if progress != nil {
			live = hostruntimecmd.StartStep(ctx, progress, uninstallStepLabel(step.name), step.privileged)
		}
		if route != nil && live != nil {
			route.set(live)
		}
		err := step.run()
		if route != nil {
			route.set(nil)
		}
		if live != nil {
			live.End(err == nil)
		}
		if err != nil {
			result = errors.Join(result, uninstallStepFailure{name: step.name, err: err})
		}
	}
	return result
}

const uninstallSystemRuntimeStep = "remove system Paperboat runtime"

// removeUserStateAfterSystemPurge keeps credentials and state while a service
// may still run or the root purge did not confirm removal. A retry can then
// still find the identity it needs. Reset applies the same gate.
func removeUserStateAfterSystemPurge(daemonStopped, runtimePurged bool, purgeState func() error) error {
	if !daemonStopped || !runtimePurged {
		return errors.New("Paperboat service termination or system runtime removal was not confirmed; user state was retained for a safe retry")
	}
	return purgeState()
}

// purgeCredentialStore and credentialStoreLocked wrap the credential store calls of
// purgeUserPaperboatState; tests replace them.
var (
	purgeCredentialStore  = config.PurgeCredentialStore
	credentialStoreLocked = config.CredentialStoreLocked
)

func purgeUserPaperboatState(command *cobra.Command, preserved []string) error {
	paths, pathErr := userPaperboatRemovalPaths(command)
	result := errors.Join(purgeCredentialStore(), pathErr)
	if credentialStoreLocked() {
		// The locked keyring cannot be searched without an unlock prompt; never claim its items are gone.
		fmt.Fprintln(command.ErrOrStderr(), "The desktop keyring is locked in this session, so any Paperboat sign-in saved in it was left there; pb can no longer use it. To remove it, run pb reset again from the unlocked desktop session.")
	}
	for _, path := range paths {
		if err := removePathPreserving(path, preserved); err != nil {
			if leftover, ok := lockedBridgeLeftover(err); ok {
				fmt.Fprintf(command.ErrOrStderr(), "Paperboat left the empty directory %s in place: another process holds it open. Delete it once that process ends.\n", leftover)
				continue
			}
			result = errors.Join(result, err)
		}
	}
	result = errors.Join(result, removeSessionOwnerRuntime(os.Geteuid(), os.Getenv, os.TempDir()))
	if home, err := os.UserHomeDir(); err == nil && runtime.GOOS == "darwin" {
		pruneEmptyParent(filepath.Join(home, "Library", "Application Support", "Paperboat"))
	}
	return result
}

// pruneEmptyParent removes dir only when it is an empty directory (macOS keeps state in
// ~/Library/Application Support/Paperboat/state; removing state must not leave the empty parent).
// os.Remove refuses a non-empty directory, so nothing Paperboat did not empty is touched.
func pruneEmptyParent(dir string) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	_ = os.Remove(dir)
}

func userPaperboatRemovalPaths(command *cobra.Command) ([]string, error) {
	var result error
	var paths []string
	configPath, _ := command.Flags().GetString("config")
	if configPath != "" {
		// Root (an elevated administrator) never deletes a directory named in a config file the login user writes.
		if cfg, err := config.Load(configPath); err == nil && filepath.IsAbs(cfg.Auth.ProfileDir) && !statedir.Privileged() {
			paths = append(paths, cfg.Auth.ProfileDir)
		}
		paths = append(paths, configPath)
	} else if path, err := config.DefaultPath(); err == nil {
		if cfg, loadErr := config.Load(path); loadErr == nil && filepath.IsAbs(cfg.Auth.ProfileDir) && !statedir.Privileged() {
			paths = append(paths, cfg.Auth.ProfileDir)
		}
		paths = append(paths, filepath.Dir(path))
	}
	if dir, err := config.DefaultCredentialDir(); err == nil {
		paths = append(paths, filepath.Dir(dir))
	}
	if path, err := userpaths.Cache("paperboat"); err == nil {
		paths = append(paths, path)
	}
	if path, err := userpaths.Config("paperboat"); err == nil {
		paths = append(paths, path)
	}
	// The pairing note is in the platform's own directory: %APPDATA% on Windows, and Library on macOS even with XDG_CONFIG_HOME set.
	if path, err := bootstrap.ReplacementPath(); err == nil {
		if _, err := os.Lstat(path); err == nil {
			paths = append(paths, filepath.Dir(path))
		}
	}
	if path, err := userpaths.State("paperboat"); err == nil {
		paths = append(paths, path)
	}
	if path, err := userpaths.Data("paperboat"); err == nil {
		paths = append(paths, path)
	}
	if root, err := helperconfig.DefaultStateRoot(os.Getenv); err == nil {
		paths = append(paths, root)
	}
	// Everything the writers keep below statedir (config, credentials, runtime state, the local API's diagnostics,
	// logs) is in statedir.UserDir(); its owned names are ownedpaths' userState. Only when it exists: resolving what
	// to delete must not create anything.
	if _, err := os.Lstat(statedir.UserDir()); err == nil {
		paths = append(paths, statedir.UserDir())
	}
	// Linux keeps the daemon's sockets and managed-SSH known_hosts under $XDG_RUNTIME_DIR/paperboat.
	// Only roots that exist: resolving what to delete must not create anything.
	for _, path := range localapi.RemovalCandidates(os.Geteuid()) {
		if _, err := os.Lstat(path); err == nil {
			paths = append(paths, path)
		}
	}
	if root, err := command.Flags().GetString("state-root"); err == nil && root != "" {
		if info, statErr := os.Stat(root); statErr == nil && !info.IsDir() {
			return nil, errors.Join(result, errors.New("refusing unsafe Paperboat removal path: --state-root is not a directory"))
		}
		paths = append(paths, filepath.Clean(root))
	}
	validPaths := paths[:0]
	for _, path := range paths {
		if !filepath.IsAbs(path) || filesystemRoot(path) {
			result = errors.Join(result, errors.New("refusing unsafe Paperboat removal path"))
			continue
		}
		validPaths = append(validPaths, filepath.Clean(path))
	}
	return validPaths, result
}

// loginUserInboxes is the Inbox of the login user the install record names (root's uninstall must name it, never
// resolve it from root's own home). That user's own pb says where it is; the default stands in when it cannot. Without
// a record there is none.
func loginUserInboxes(ctx context.Context) []string {
	record, err := readInstall()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if executable, err := os.Executable(); err == nil {
		output, err := loginUserOutput(ctx, executable, "inbox", "path")
		if path := strings.TrimSpace(string(output)); err == nil && filepath.IsAbs(path) && filepath.Clean(path) == path && !filesystemRoot(path) {
			return []string{path}
		}
	}
	return inboxesOf(record)
}

// loginUserOutput is hostinstall.LoginUserOutput; a variable for tests.
var loginUserOutput = hostinstall.LoginUserOutput

func inboxesOf(record statedir.Install) []string {
	if !filepath.IsAbs(record.Home) || filesystemRoot(record.Home) {
		return nil
	}
	return []string{inbox.DefaultBelow(filepath.Clean(record.Home))}
}

func uninstallInboxPaths(command *cobra.Command) ([]string, error) {
	roots := make(map[string]struct{})
	if root, err := helperconfig.DefaultStateRoot(os.Getenv); err == nil {
		roots[filepath.Clean(root)] = struct{}{}
	}
	if root, err := command.Flags().GetString("state-root"); err == nil && strings.TrimSpace(root) != "" {
		absolute, absoluteErr := filepath.Abs(root)
		if absoluteErr != nil {
			return nil, absoluteErr
		}
		roots[filepath.Clean(absolute)] = struct{}{}
	}
	paths := make(map[string]struct{})
	if path, err := inbox.DefaultPath(); err == nil {
		paths[filepath.Clean(path)] = struct{}{}
	}
	for root := range roots {
		registrationPath := filepath.Join(root, "machine-registration.json")
		info, err := os.Lstat(registrationPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 8192 {
			return nil, commandPreparationFailure{step: prepareInboxPreservation, cause: err}
		}
		encoded, err := os.ReadFile(registrationPath)
		if err != nil {
			return nil, err
		}
		var registration struct {
			InboxPath string `json:"inbox_path"`
		}
		if err := json.Unmarshal(encoded, &registration); err != nil || !filepath.IsAbs(registration.InboxPath) || filepath.Clean(registration.InboxPath) != registration.InboxPath || filesystemRoot(registration.InboxPath) {
			return nil, commandPreparationFailure{step: prepareInboxPreservation, cause: err}
		}
		paths[registration.InboxPath] = struct{}{}
	}
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	sort.Strings(result)
	return result, nil
}

// removePathPreserving removes what Paperboat owns (ownedpaths) of one removal root, the root itself when nothing
// else is left in it, and never a preserved Inbox or anything behind a link.
func removePathPreserving(root string, preserved []string) error {
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) || filesystemRoot(root) {
		return errors.New("refusing unsafe Paperboat removal path")
	}
	if linkedDirectory(root) {
		for _, keep := range preserved {
			if pathWithinOrEqual(root, filepath.Clean(keep)) {
				return errors.New("refusing to traverse an unsafe Paperboat cleanup path containing the Inbox")
			}
		}
		return nil // the user linked the directory somewhere else; foreignUserPaths reports it
	}
	_, err := removeOwned(root, preserved, ownedpaths.ForRoot(root))
	return err
}

func linkedDirectory(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	linked, err := unsafeCleanupPathTraversal(path, info)
	if err != nil || !linked {
		return false
	}
	target, err := os.Stat(path)
	return err == nil && target.IsDir()
}

// removeOwned removes the entry at path, which Paperboat owns; of a directory only the entries in owned (nil: all).
// kept reports that something was left on purpose.
func removeOwned(path string, preserved []string, owned ownedpaths.Tree) (kept bool, result error) {
	containsInbox := false
	for _, keep := range preserved {
		keep = filepath.Clean(keep)
		if pathWithinOrEqual(keep, path) {
			// The Inbox or inside it. Preserve the complete Inbox tree, including user-created content unknown to us.
			return true, nil
		}
		containsInbox = containsInbox || pathWithinOrEqual(path, keep)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	linked, err := unsafeCleanupPathTraversal(path, info)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if linked || !info.IsDir() || owned == nil && !containsInbox {
		if containsInbox {
			return false, errors.New("refusing to traverse an unsafe Paperboat cleanup path containing the Inbox")
		}
		return false, os.RemoveAll(path) // a link is removed as an entry
	}
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	kept = containsInbox
	for _, entry := range entries {
		child, ok := owned.Child(entry.Name())
		if !ok {
			kept = true
			continue
		}
		childKept, err := removeOwned(filepath.Join(path, entry.Name()), preserved, child)
		kept = kept || childKept
		result = errors.Join(result, err)
	}
	if kept || result != nil {
		return kept, result
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, nil
}

// foreignUserPaths lists what uninstall and reset leave in the removal roots because Paperboat did not create it.
func foreignUserPaths(roots, preserved []string) []string {
	found := map[string]bool{}
	var walk func(path string, owned ownedpaths.Tree)
	walk = func(path string, owned ownedpaths.Tree) {
		entries, err := os.ReadDir(path)
		if err != nil || owned == nil {
			return // gone, not a directory, or owned whole
		}
		for _, entry := range entries {
			path := filepath.Join(path, entry.Name())
			if insidePreserved(path, preserved) {
				continue
			}
			child, ok := owned.Child(entry.Name())
			if !ok {
				// A custom profile or state directory in here is a removal root of its own.
				if !slices.ContainsFunc(roots, func(root string) bool { return pathWithinOrEqual(path, root) }) {
					found[path] = true
				}
			} else if info, err := os.Lstat(path); err == nil && info.IsDir() {
				if linked, err := unsafeCleanupPathTraversal(path, info); err == nil && !linked {
					walk(path, child)
				}
			}
		}
	}
	for _, root := range roots {
		if linkedDirectory(root) {
			found[root] = true
		} else if !insidePreserved(root, preserved) {
			walk(root, ownedpaths.ForRoot(root))
		}
	}
	// Two roots can be one directory in two spellings (macOS, Windows).
	result := make([]string, 0, len(found))
	for path := range found {
		result = append(result, path)
	}
	sort.Strings(result)
	unique := result[:0]
	for _, path := range result {
		if !slices.ContainsFunc(unique, func(seen string) bool { return pathWithinOrEqual(seen, path) && pathWithinOrEqual(path, seen) }) {
			unique = append(unique, path)
		}
	}
	return unique
}

func insidePreserved(path string, preserved []string) bool {
	return slices.ContainsFunc(preserved, func(keep string) bool { return pathWithinOrEqual(filepath.Clean(keep), path) })
}

// foreignPathsOf is foreignUserPaths of this command's removal roots.
func foreignPathsOf(command *cobra.Command, preserved []string) []string {
	roots, _ := userPaperboatRemovalPaths(command)
	return foreignUserPaths(platformUserRemovalRoots(roots), preserved)
}

// stillPresent keeps the paths that exist now: foreign paths are found before the removal steps, and root's removal of
// the system state takes some of them (a macOS uninstall listed user/runtime folders that were already gone).
func stillPresent(paths []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(path string) bool {
		_, err := os.Lstat(path)
		return errors.Is(err, os.ErrNotExist)
	})
}

func printForeignPaths(output io.Writer, paths []string) {
	if len(paths) == 0 {
		return
	}
	fmt.Fprintln(output, "Left in place, because Paperboat did not create them:")
	for _, path := range paths {
		fmt.Fprintln(output, "  "+path)
	}
}

func pathWithinOrEqual(root, candidate string) bool {
	// macOS and Windows volumes are case-insensitive by default: the note lives under "paperboat" and the daemon's
	// state under "Paperboat", one directory, so a case-sensitive match removed the preserved diagnostics (F1-09).
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		root, candidate = strings.ToLower(root), strings.ToLower(candidate)
	}
	relative, err := filepath.Rel(root, candidate)
	return err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)))
}

func filesystemRoot(path string) bool {
	path = filepath.Clean(path)
	return path == filepath.VolumeName(path)+string(os.PathSeparator)
}

// uninstallJSONResult is the success result of `pb uninstall --json`.
func uninstallJSONResult(hostname string) map[string]any {
	// inbox_preserved: no file in the Inbox was deleted (an empty Inbox is removed; inbox_kept lists a kept one).
	return map[string]any{"uninstalled": true, "hostname": hostname, "inbox_preserved": true}
}

// addYesFlags registers --yes and keeps the old typed-confirmation flags as hidden aliases of it (both given, non-empty).
func addYesFlags(command *cobra.Command, usage string) {
	command.Flags().BoolP("yes", "y", false, usage)
	for _, name := range []string{"confirmation", "hostname"} {
		command.Flags().String(name, "", "same as --yes (deprecated)")
		_ = command.Flags().MarkHidden(name)
	}
}

// removalInputIsTerminal is the terminal check of confirmRemoval; tests replace it.
var removalInputIsTerminal = updateInputIsTerminal

// confirmRemoval asks question [y/N] in a terminal. --yes (or an old confirmation flag) skips it; without a terminal,
// or with --json, it refuses with one line naming --yes.
func confirmRemoval(command *cobra.Command, question, name string) error {
	oldPhrase, _ := command.Flags().GetString("confirmation")
	oldHost, _ := command.Flags().GetString("hostname")
	if yes, _ := command.Flags().GetBool("yes"); yes || strings.TrimSpace(oldPhrase) != "" && strings.TrimSpace(oldHost) != "" {
		return nil
	}
	if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput || !removalInputIsTerminal(command) {
		return usageError{err: errors.New("confirmation needed"), publicMessage: name + " needs --yes when it is not run in a terminal.", refusal: true}
	}
	fmt.Fprint(command.ErrOrStderr(), question+" [y/N] ")
	answer, err := bufio.NewReader(io.LimitReader(command.InOrStdin(), 128)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		return usageError{err: errors.New("not confirmed"), publicMessage: "Nothing was removed.", refusal: true}
	}
	return nil
}

// keptOpenSSHMessage is the one line pb uninstall prints when Paperboat had installed Microsoft OpenSSH: it stays.
func keptOpenSSHMessage(root string) string {
	return "Kept OpenSSH (" + root + "): other programs may use it. Remove it from Settings > Apps if you don't need it."
}
