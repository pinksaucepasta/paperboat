// Command pb is the invisible terminal wrapper for the
// Paperboat platform. `pb <machine>` attaches an enrolled machine
// through Paperboat auth and bridges local file pastes into
// remote TUIs. Cross-service calls run behind interfaces so protocol behavior
// remains independently testable.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/pinksaucepasta/paperboat/cli/internal/commandhint"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/dnsfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	filetransfer "github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/dnscap"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func main() {
	if err := statedir.StartAsLoginUser(); err != nil {
		os.Exit(reportLoginUserFailure(os.Args[1:], err, os.Stdout, os.Stderr))
	}
	if err := enforceOperatorGate(os.Args[1:]); err != nil {
		os.Exit(reportLoginUserFailure(os.Args[1:], err, os.Stdout, os.Stderr))
	}
	// A root CLI continues as the login user before anything reads or writes state (profiles, DNS file, diagnostics,
	// config), so `sudo pb X` is `pb X`. Admin commands stay root.
	if err := becomeLoginUserUnlessAdmin(os.Args[1:]); err != nil {
		os.Exit(reportLoginUserFailure(os.Args[1:], err, os.Stdout, os.Stderr))
	}
	dnscap.Install()                                                 // a dead first DNS server costs one lookup, not every one
	httptransport.UseForDefaultTransport()                           // plain clients (sign-in among them) use the OS proxy and PAC too
	httptransport.SetRouteSource(routeSource(statedir.Privileged())) // pb, the daemon and its workers are all this binary
	startCPUProfile()
	startProfileDumps()
	code := mainExit()
	safego.Hold() // a goroutine's panic is being reported: it ends the process
	os.Exit(code)
}

// runCLI runs the command line under the reporter; a var so a test child can make it panic (mainExit's
// recover-report-exit path has no other trigger).
var runCLI = runWithReporter

func mainExit() (exitCode int) {
	ctx := supportref.WithContext(context.Background(), supportref.New())
	// These invocation-owned signals are ordinary cancellation. Keep custom
	// cancellation causes elsewhere intact rather than classifying the private
	// cause attached by os/signal.NotifyContext as an operational failure.
	ctx, cancel := context.WithCancel(ctx)
	// A UAC re-run (Windows) stops when the unelevated pb that started it ends: Ctrl-C there, its bound or its crash.
	elevation.WatchElevatingParent(cancel)
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)
	signalDone := make(chan struct{})
	stopped := ctx.Done() // ctx is reassigned below; the goroutine waits on this one
	go func() {
		defer close(signalDone)
		select {
		case <-interrupts:
			cancel()
		case <-stopped:
		}
	}()
	defer func() {
		signal.Stop(interrupts)
		cancel()
		<-signalDone
	}()
	dnsfile.Open(localapi.DNSFile())
	errorreport.UseCommand(os.Args[1:])
	errorreport.UseServerAccess(errorreport.ServerAccess{Sign: signReport})
	reporter := errorreport.FromEnvironment()
	restoreReporter := errorreport.Install(reporter)
	defer restoreReporter()
	selector.ReportFailure = reportScreenFailure
	component := processComponent(os.Args[1:])
	ctx, closeDiagnostics := openProcessDiagnostics(ctx, os.Args[1:], reporter, os.Stderr)
	closeDiagnostics = sync.OnceFunc(closeDiagnostics)
	defer func() {
		safego.Hold() // the panic report below needs the diagnostics open, and closes them itself
		closeDiagnostics()
	}()
	reportGoroutinePanics(ctx, reporter, component, closeDiagnostics)
	defer func() {
		if failure := recover(); failure != nil {
			panicErr, ok := failure.(error)
			if !ok {
				panicErr = errors.New("process panic")
			}
			reporter.CaptureFailure(ctx, component, "process", "process", "process_panic", panicErr)
			if jsonArgumentRequested(os.Args[1:]) {
				_ = writeCLIJSONError(os.Stdout, &api.APIError{Code: "unexpected_failure", SupportReference: supportref.FromContext(ctx)})
			} else {
				fmt.Fprintf(os.Stderr, "pb: Paperboat stopped unexpectedly. Retry; if this continues, contact support with reference %s.\n", supportref.FromContext(ctx))
			}
			// Root host-service steps keep diagnostics in memory only, so stderr (their caller's terminal and failure
			// record) is the one place the panic site survives.
			writePanicDetail(os.Stderr, failure, debug.Stack())
			exitCode = 1
		}
	}()
	return runCLI(ctx, os.Args[1:], os.Stdout, os.Stderr, reporter)
}

// reportGoroutinePanics reports a panic in a long-lived goroutine (see safego) like one on the main goroutine. The
// panic then ends the process as it always did, printing its own stack.
func reportGoroutinePanics(ctx context.Context, reporter *errorreport.Reporter, component string, closeDiagnostics func()) {
	safego.SetReporter(func() {
		reporter.CaptureFailure(ctx, component, "process", "process", "process_panic", reporting.PanicFailure{})
		fmt.Fprintf(os.Stderr, "pb: Paperboat stopped unexpectedly. If this continues, contact support with reference %s.\n", supportref.FromContext(ctx))
	}, func(context.Context) { closeDiagnostics() }) // bounded: two seconds for logs, disk and Sentry
}

// maxPanicStack bounds the stack printed for a panic: the panicking goroutine's frames, not a full dump.
const maxPanicStack = 8 << 10

func writePanicDetail(w io.Writer, failure any, stack []byte) {
	if len(stack) > maxPanicStack {
		stack = append(stack[:maxPanicStack:maxPanicStack], "\n...(truncated)\n"...)
	}
	_, _ = fmt.Fprintf(w, "pb: panic: %v\n%s", failure, stack)
}

// daemonLifecycle reports pb daemon start|stop|restart|status: a person's commands, unlike the daemon's own processes.
func daemonLifecycle(command *cobra.Command) bool {
	if command.Parent() == nil || command.Parent().Name() != "daemon" {
		return false
	}
	switch command.Name() {
	case "start", "stop", "restart", "status":
		return true
	}
	return false
}

func processComponent(args []string) string {
	// Asked several times by every command: building the whole command tree is only needed when the answer can differ.
	if !slices.ContainsFunc(args, func(arg string) bool { return arg == "daemon" || strings.HasPrefix(arg, "__runtime-") }) {
		return "pb"
	}
	root := newRootCommand()
	command, _, err := root.Find(args)
	if err != nil || command == nil {
		return "pb"
	}
	lifecycle := daemonLifecycle(command)
	for command.Parent() != nil && command.Parent() != root {
		command = command.Parent()
	}
	if command.Name() == "daemon" && !lifecycle || strings.HasPrefix(command.Name(), "__runtime-") {
		return "paperboatd"
	}
	return "pb"
}

var errUsage = errors.New("command usage error")

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runWithReporter(ctx, args, stdout, stderr, nil)
}

func runWithReporter(ctx context.Context, args []string, stdout, stderr io.Writer, reporter *errorreport.Reporter) int {
	return runWithInput(ctx, args, nil, stdout, stderr, reporter)
}

// runWithInput is runWithReporter with the command's standard input given: nil means the process stdin. `pb mcp` passes
// an empty reader so a tool call can never read the stdin that carries its own JSON-RPC frames.
func runWithInput(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, reporter *errorreport.Reporter) (exitCode int) {
	if supportref.FromContext(ctx) == "" {
		ctx = supportref.WithContext(ctx, supportref.New())
	}
	root := newRootCommand()
	if stdin != nil {
		root.SetIn(stdin)
	}
	operation := "command"
	if resolved, _, err := root.Find(args); err == nil && resolved != nil {
		for resolved.Parent() != nil && resolved.Parent() != root {
			resolved = resolved.Parent()
		}
		operation = errorreport.Operation(resolved.Name())
	}
	ctx, finishObservation := reporter.Start(ctx, processComponent(args), operation)
	outcome := "failed"
	defer func() {
		if failure := recover(); failure != nil {
			finishObservation("failed")
			panic(failure)
		}
		if exitCode != 0 && outcome == "success" {
			outcome = "failed"
		}
		if exitCode == 0 && outcome == "failed" {
			outcome = "success"
		}
		finishObservation(outcome)
	}()
	root.SetOut(stdout)
	root.SetErr(stderr)
	args = markRemoteCommand(root, args)
	if jsonArgumentRequested(args) {
		if cliArgumentPresent(args, "--version", "-v") && !subcommandOwnsVersionFlag(root, args) {
			outcome = "success"
			if err := writeCLIJSON(stdout, map[string]any{"command": "pb", "version": buildinfo.Version}); err != nil {
				return 1
			}
			return 0
		}
		if cliArgumentPresent(args, "--help", "-h") {
			outcome = "success"
			if err := writeCLIJSON(stdout, cliCommandHelp(root, args)); err != nil {
				return 1
			}
			return 0
		}
	}
	resolvedArgs, preferenceContext, preferenceErr := preparePreferences(root, args, ctx)
	if preferenceErr != nil && preferenceSetupInvocation(root, args) {
		fmt.Fprintln(stderr, "pb:", asPreferenceLoadFailure(preferenceErr).Error(), "This command continues without them.")
		resolvedArgs, preferenceContext, preferenceErr = preparePreferences(root, append([]string{"--no-customization"}, args...), ctx)
	}
	var executed *cobra.Command
	err := preferenceErr
	if err != nil {
		err = asPreferenceLoadFailure(err)
	}
	if err == nil {
		if found, _, findErr := root.Find(resolvedArgs); findErr != nil {
			err = commandInvocationError(found, findErr)
		} else {
			if !slices.Equal(resolvedArgs, args) { // a shortcut can name another server
				errorreport.UseCommand(resolvedArgs)
				reporter.ApplyChoice()
			}
			root.SetArgs(resolvedArgs)
			executed, err = root.ExecuteContextC(preferenceContext)
		}
	}
	if err == nil {
		outcome = "success"
		if executed != nil && setupOperation(operation) {
			if directory, dirErr := processDiagnosticsDirectory(ctx, executed); dirErr == nil {
				clearSetupFailure(directory)
			}
		}
		return 0
	}
	failure := classifyCommandFailure(err)
	switch failure.kind {
	case commandCanceled, commandInteractiveCanceled:
		outcome = "canceled"
	case commandUsage, commandRejected:
		outcome = "rejected"
	}
	diagnosticReference := ""
	setupFault, observed := errorreport.Fault{}, errorreport.Fault{}
	refusedRecording := false // a normal state with its own next step: nothing to report or refer to
	if remote, ok := failure.owner.(*localapi.RemoteError); ok {
		refusedRecording = recordingRefusals[remote.Code] != ""
	}
	if failure.kind != commandCanceled && failure.kind != commandInteractiveCanceled && !refusedRecording {
		faultCtx := ctx
		if supportref.Valid(failure.supportReference) {
			faultCtx = supportref.WithContext(ctx, failure.supportReference)
		}
		if failure.kind == commandUnexpected {
			observed = reporter.CaptureFailure(faultCtx, processComponent(args), operation, "command", "unexpected_cli_failure", err)
			diagnosticReference = observed.SupportReference
			if directory, dirErr := processDiagnosticsDirectory(ctx, executed); dirErr == nil {
				_ = recordUnexpectedFailureCause(directory, operation, diagnosticReference, err)
			}
		} else if capturesSetupFailure(failure.kind, operation, failure.owner) {
			setupFault = reporter.CaptureSetupFailure(faultCtx, processComponent(args), operation, "command", "command_failed", err)
			observed, diagnosticReference = setupFault, setupFault.SupportReference
			if directory, dirErr := processDiagnosticsDirectory(ctx, executed); dirErr == nil {
				_ = recordSetupFailure(directory, setupFault, time.Now())
			}
		} else if failure.kind == commandOperational || failure.kind == commandDeadline || failure.kind == commandRejected {
			observed = reporter.ObserveFailure(faultCtx, processComponent(args), operation, "command", "command_failed", err)
			diagnosticReference = observed.SupportReference
		}
	}

	jsonOutput := jsonArgumentRequested(args)
	if executed != nil && jsonOutputRequested(executed) {
		jsonOutput = true
	}
	if executed != nil {
		if cachePath, _, _, ok := cliUpdatePolicyCacheFor(executed); ok {
			forgetUpdatePolicyAfterRefusal(cachePath, err)
		}
	}
	if failure.presented {
		return presentedCommandExitCode(failure)
	}
	if failure.kind == commandInteractiveCanceled {
		if jsonOutput {
			_ = writeCLIJSONError(stdout, err)
			return 130
		}
		return 0
	}
	if failure.kind == commandCanceled {
		for command := executed; command != nil; command = command.Parent() {
			if command.Name() == "daemon" && command.Parent() == root && !daemonLifecycle(executed) {
				return 0
			}
		}
		if jsonOutput {
			_ = writeCLIJSONError(stdout, err)
		} else {
			fmt.Fprintln(stderr, "pb: Operation canceled.")
		}
		return 130
	}
	if failure.kind == commandUsage {
		if jsonOutput {
			_ = writeCLIJSONError(stdout, err)
		} else {
			fmt.Fprintln(stderr, "pb:", commandFailureMessage(err, failure))
			if printsUsage(err) {
				usage := root
				if executed != nil {
					usage = executed
				}
				usage.SetOut(stderr)
				_ = usage.Usage()
			}
		}
		return 2
	}
	if failure.kind == commandNativeExit {
		observeSSHFailure(ctx, reporter, processComponent(args), operation, err)
		if exit, ok := failure.owner.(interface{ ExitCode() int }); ok {
			if _, ok := failure.owner.(jsonFailureExitCodeError); ok && jsonOutput {
				_ = writeCLIJSONError(stdout, err)
			}
			if code := exit.ExitCode(); code >= 0 && code <= 255 {
				return code
			}
		}
		return 1
	}

	code := 1
	// pb doctor keeps 1 for "a problem was found": a run that could not diagnose is 2.
	if executed != nil && executed.Name() == "doctor" && executed.Parent() == root {
		code = 2
	}
	cause, causeShown := failureCause(failure.kind, operation, internalCommand(executed), err)
	if jsonOutput {
		_ = writeCLIJSONErrorWithReference(stdout, err, diagnosticReference, cause, func(message string) string { return withOlderServer(executed, message, err) })
		return code
	}
	if message := commandFailureMessage(err, failure); message != "" {
		// failure.supportReference is set only when a remote answer carried the reference.
		message = withOlderServer(executed, withGenericCause(message, setupFault), err)
		if !supportNeeded(failure, observed) {
			diagnosticReference = ""
		}
		fmt.Fprintln(stderr, cliout.Paint(cliout.Color(stderr), "1", "pb:"), commandhint.Rewrite(withSupportReference(message, diagnosticReference, supportref.Valid(failure.supportReference))))
		if cause != "" && !causeShown {
			fmt.Fprintln(stderr, "pb: cause:", commandhint.Rewrite(cause))
		}
	}
	if failure.execCount == 1 && failure.execCode > 0 && failure.execCode <= 255 {
		return presentedCommandExitCode(failure)
	}
	return code
}

func newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "pb [machine] [new]",
		Short: "Your machines, terminals, links and files",
		Long: `Run pb alone in a terminal to see your machines and running sessions, share a port and send files.
In scripts, use the commands below with --json: they never open a menu or ask a question.

pb 3000 shares that port with a link that ends by itself (short for pb tunnel 3000).
pb COMMAND --help explains a command; add --json for a structured version.
Shortcuts and command defaults come from your settings (pb config); flags you type always win and
--no-customization ignores them.

Exit status is 0 on success, 1 when a command fails, 2 for wrong use and 130 when cancelled.
pb exec and the ssh tools return the remote command's exit status instead; pb doctor and pb wait
have their own statuses, named in their help.`,
		Example: "  pb                            open home\n  pb ls                         your machines and whether they are online\n  pb connect studio             a terminal on studio\n  pb 3000                       a link to port 3000 on this computer\n  pb send photo.jpg --to studio\n  pb exec studio -- uptime\n  pb doctor                     what is wrong and how to fix it",
		Args: commandArgs(func(command *cobra.Command, args []string) error {
			if command.ArgsLenAtDash() == 1 && len(args) >= 2 {
				return nil
			}
			return terminalArgs(0)(command, args)
		}),
		RunE: func(command *cobra.Command, args []string) error {
			if command.ArgsLenAtDash() == 1 {
				return actionExecCobra(command, args, true)
			}
			if len(args) == 0 {
				serverFlag := command.Flags().Lookup("server")
				if serverFlag != nil && serverFlag.Changed {
					cfg, err := config.Load(configPathFlag(command))
					if err != nil {
						return err
					}
					server, _ := command.Flags().GetString("server")
					normalized, err := config.NormalizeServerURL(server)
					if err != nil {
						return invocationError(err)
					}
					cfg.SetServer(normalized)
					if err := cfg.Save(); err != nil {
						return err
					}
					input, interactive := command.InOrStdin().(*os.File)
					if !interactive || !term.IsTerminal(int(input.Fd())) {
						if jsonOutputRequested(command) {
							return writeCLIJSON(command.OutOrStdout(), map[string]any{"server": normalized, "path": cfg.Path(), "updated": true})
						}
						return nil
					}
				}
				if jsonOutputRequested(command) {
					return writeCLIJSON(command.OutOrStdout(), map[string]any{"command": "pb", "version": buildinfo.Version, "commands": cliCommandCatalog(command.Root())})
				}
				return actionHome(command)
			}
			if jsonOutputRequested(command) {
				return unsupportedJSONOutputError{command: "pb terminal shorthand; use `pb exec --json` for machine output"}
			}
			if err := validateConnectInvocation(command); err != nil {
				return err
			}
			return actionConnect(command, actionContext(command, args))
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.Version = buildinfo.Version
	root.SetVersionTemplate(versionDisplay(buildinfo.Version))
	root.InitDefaultVersionFlag()
	root.Flags().Lookup("version").Shorthand = "v"
	root.SetFlagErrorFunc(func(command *cobra.Command, err error) error { return commandInvocationError(command, err) })
	root.PersistentFlags().String("config", "", "path to the CLI config file")
	root.PersistentFlags().String("server", "", "paperboat-server base URL override")
	root.PersistentFlags().String("workspace", "", "resource workspace selector: personal or a team slug")
	root.PersistentFlags().Bool("json", false, "print machine-readable JSON")
	root.PersistentFlags().Bool("no-customization", false, "ignore local shortcuts, command defaults, and TUI preferences")
	root.SetHelpCommand(newCLIHelpCommand(root))
	root.PersistentPreRunE = func(command *cobra.Command, args []string) error {
		if err := command.ValidateRequiredFlags(); err != nil {
			return invocationError(err)
		}
		if err := command.ValidateFlagGroups(); err != nil {
			// The registered audience flags are the only exclusive group. Build
			// public prose from their names, without exposing Cobra argument text.
			private := command.Flags().Lookup("private")
			team := command.Flags().Lookup("team")
			if private != nil && team != nil && private.Changed && team.Changed {
				return usageError{err: err, publicMessage: "Flags --team and --private are mutually exclusive. Choose one audience."}
			}
			return invocationError(err)
		}
		if err := captureWorkspaceInvocation(command, args); err != nil {
			return err
		}
		if err := prepareJSONCommand(command); err != nil {
			return err
		}
		applyClientCaps(command)
		return checkCLIUpdatePolicy(command)
	}
	addConnectFlags(root)

	connect := &cobra.Command{Use: "connect <machine> [new]", Short: "Open a terminal on a machine", Args: commandArgs(func(command *cobra.Command, args []string) error {
		if len(args) == 0 && hostDependenciesOf(command.Context()).isTerminal() {
			return nil
		}
		return terminalArgs(1)(command, args)
	}), RunE: func(command *cobra.Command, args []string) error {
		if len(args) == 0 {
			name, err := chooseTerminalMachine(command, "Connect to")
			if err != nil {
				return err
			}
			args = []string{name}
		}
		if err := validateConnectInvocation(command); err != nil {
			return err
		}
		return actionConnect(command, actionContext(command, args))
	}}
	addConnectFlags(connect)
	root.AddCommand(connect)
	newTerminal := &cobra.Command{
		Use: "new", Short: "Open a fresh terminal on this machine in the current directory",
		Long: "Create and attach a fresh durable terminal on this enrolled machine in the current directory. Its runtime must be running and the selected workspace must authorize this machine. Use --name to name the new session; use pb session attach to reconnect later. --record records it from its first output, or opens nothing.",
		Args: commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, args []string) error {
			if err := validateConnectInvocation(command); err != nil {
				return err
			}
			if command.Flags().Changed("session") {
				return localArgumentError("pb new always creates a fresh session; use `pb session attach` to reconnect")
			}
			machineID, cwd, err := localTerminalTarget()
			if err != nil {
				return err
			}
			return actionConnectTargetInDirectory(command, actionContext(command, nil), machineID, cwd)
		},
	}
	addConnectFlags(newTerminal)
	_ = newTerminal.Flags().MarkHidden("session") // pb new always creates a fresh session; the flag is refused
	root.AddCommand(newTerminal)
	execCommand := &cobra.Command{Use: "exec <machine> [flags] [--] <argv...>", Short: "Run one command on a machine", Args: commandArgs(cobra.ArbitraryArgs), RunE: func(command *cobra.Command, args []string) error {
		return actionExecCobra(command, args, false)
	}}
	execCommand.Flags().String("cwd", "", "working directory on the machine: absolute in its own form, or relative to its workspace root (the default)")
	execCommand.Flags().Duration("timeout", 0, "stop the command after this long, including its start (maximum 24h)")
	execCommand.Flags().Bool("pty", false, "allocate a remote terminal sized like this one")
	execCommand.Flags().StringArray("env", nil, "set a remote environment variable NAME=value (repeatable; each name once)")
	execCommand.Flags().Bool("json", false, "emit paperboat.exec-event/v1 JSON Lines")
	execCommand.Flags().Bool("record", false, "record this run (output only, never input)")
	root.AddCommand(execCommand)
	sshCommand := &cobra.Command{Use: "ssh [user@]<machine> [<OpenSSH arguments...>]", Short: "Connect to a machine with OpenSSH", Long: "Connect to a machine with OpenSSH over Paperboat.\n\nForwarding follows the machine's sshd: port and agent forwarding work as it allows; pb never requests X11 and does not strip -X/-Y. Windows machines cannot forward an agent (a Microsoft OpenSSH limitation); port forwarding works there.\n\nOn Windows, pb install sets up Git (core.sshCommand) so that clone, pull and push over ssh reach your machines; other addresses still use Git's own ssh. An ssh program you chose for Git yourself is left alone. If you install Git later, run pb install again; pb ssh doctor says when that applies.\n\nOn Windows, `pb ssh <machine> -- <ssh options> ...` run from a PowerShell pipeline or background job can hang after the command finishes (a Win32-OpenSSH issue: ssh.exe waits on an open input pipe). Run it from cmd with `<NUL`, or from an interactive console.", Args: commandArgs(cobra.ArbitraryArgs), RunE: actionSSH}
	sshCommand.Flags().String("user", "", "remote operating-system user")
	sshTrustHost := &cobra.Command{Use: "trust-host <machine>", Short: "Approve a changed SSH host identity", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionSSHTrustHost}
	sshTrustHost.Flags().String("fingerprint", "", "exact pending SHA256 fingerprint to trust (required outside a terminal and with --json)")
	sshTrustHost.Flags().Bool("json", false, "print JSON")
	sshCommand.AddCommand(sshTrustHost)
	sshDoctor := &cobra.Command{Use: "doctor <machine>", Short: "Check SSH integration for a machine", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionSSHDoctor}
	sshDoctor.Flags().Bool("json", false, "print JSON")
	sshCommand.AddCommand(sshDoctor)
	root.AddCommand(sshCommand)
	root.AddCommand(newManagedSSHToolCommand("scp"))
	root.AddCommand(newManagedSSHToolCommand("sftp"))
	root.AddCommand(newManagedSSHToolCommand("rsync"))
	sshProxyCommand := &cobra.Command{Use: "__ssh-proxy", Hidden: true, Args: commandArgs(cobra.NoArgs), RunE: actionSSHProxy}
	sshProxyCommand.Flags().String("host", "", "")
	sshProxyCommand.Flags().String("port", "", "")
	sshProxyCommand.Flags().String("user", "", "")
	sshProxyCommand.Flags().Bool("service", false, "")
	root.AddCommand(sshProxyCommand)
	root.AddCommand(&cobra.Command{Use: gitSSHCommand, Hidden: true, DisableFlagParsing: true, RunE: actionGitSSH})
	sshCertificateCommand := &cobra.Command{Use: "__ssh-certificate", Hidden: true, Args: commandArgs(cobra.NoArgs), RunE: actionSSHCertificate}
	sshCertificateCommand.Flags().String("host", "", "")
	root.AddCommand(sshCertificateCommand)
	sshKnownHostsCommand := &cobra.Command{Use: "__ssh-known-hosts", Hidden: true, Args: commandArgs(cobra.NoArgs), RunE: actionSSHKnownHosts}
	sshKnownHostsCommand.Flags().String("host", "", "")
	sshKnownHostsCommand.Flags().String("port", "", "")
	sshKnownHostsCommand.Flags().String("key", "", "")
	sshKnownHostsCommand.Flags().Bool("service", false, "")
	root.AddCommand(sshKnownHostsCommand)
	root.AddCommand(trayFeedCommand())
	root.AddCommand(pushHeldFilesCommand())
	root.AddCommand(joinVersionCommand())

	root.AddCommand(workspaceSwitchCommand())
	root.AddCommand(environmentVariablesCobraCommand())
	root.AddCommand(teamCobraCommand())
	root.AddCommand(accountCobraCommand())
	root.AddCommand(versionCommand())

	root.AddCommand(doctorCommandV1())
	ping := &cobra.Command{Use: "ping <machine>", Short: "Measure authenticated connectivity to a machine", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionPing}
	ping.Flags().Int("count", 4, "number of round trips to measure")
	ping.Flags().Duration("timeout", 10*time.Second, "timeout for each sample, the first one including connection setup")
	ping.Flags().Bool("json", false, "print JSON")
	root.AddCommand(ping)
	root.AddCommand(whoisCommand())
	relay := &cobra.Command{Use: "relay", Short: "List the relays your connections may use"}
	relayList := &cobra.Command{Use: "list", Short: "List Paperboat relay regions and self-hosted relays", Args: commandArgs(cobra.NoArgs), RunE: actionRelayList}
	relayList.Flags().Bool("json", false, "print JSON")
	relay.AddCommand(relayList)
	root.AddCommand(relay)
	root.AddCommand(edgeCommand())
	root.AddCommand(policyCobraCommand())
	root.AddCommand(apiTokenCobraCommand())
	root.AddCommand(recipeCobraCommand())

	root.AddCommand(authLoginCommand())
	root.AddCommand(authCobraCommand())
	logout := &cobra.Command{Use: "logout", Short: "Sign out on this computer", Args: commandArgs(cobra.NoArgs), RunE: actionRun(authLogout)}
	logout.Flags().Bool("json", false, "print JSON")
	root.AddCommand(logout)
	root.AddCommand(configCobraCommand())
	root.AddCommand(tunnelCobraCommandV1())
	root.AddCommand(domainCobraCommand())
	root.AddCommand(portCobraCommand(), discoverCobraCommand(), wakeCobraCommand(), exitCobraCommand())
	access := &cobra.Command{Use: "access", Short: "Open a private link or machine port on this computer", Args: commandArgs(cobra.NoArgs)}
	access.AddCommand(accessTunnelCobraCommandV1())
	access.AddCommand(accessMachineCobraCommandV1())
	root.AddCommand(access)
	root.AddCommand(inboxCobraCommand())
	root.AddCommand(recordingsCobraCommand())
	root.AddCommand(sessionCobraCommand())
	root.AddCommand(userMachineCobraCommand())
	machines := machineListCommand()
	machines.Use, machines.Short = "ls", "List your machines (short for pb machine list)"
	root.AddCommand(machines)
	root.AddCommand(pairCommand())
	root.AddCommand(setupCommand())
	root.AddCommand(updateCommand())
	root.AddCommand(uninstallCommand())
	root.AddCommand(setCommand())
	root.AddCommand(trustCommand())
	root.AddCommand(freshEnrollmentResetCommand())
	root.AddCommand(manualInstallCommand())
	root.AddCommand(sendCommand(), shareCommand())
	root.AddCommand(mcpCommand())
	root.AddCommand(statusCommand())
	root.AddCommand(waitCommand())
	root.AddCommand(bugreportCommand())
	daemon := daemoncmd.NewCommand()
	for _, sub := range daemon.Commands() {
		if run := sub.RunE; run != nil && daemonLifecycle(sub) {
			sub.RunE = func(command *cobra.Command, args []string) error {
				return rejectAdministratorRequired(run(command, args))
			}
		}
	}
	root.AddCommand(daemon, serviceCommand())
	resolve := daemoncmd.ResolveCommand()
	resolve.Args = commandArgs(resolve.Args)
	resolveRun := resolve.RunE
	resolve.RunE = func(command *cobra.Command, args []string) error {
		return explainNoLocalService(configPathFlag(command), rejectDaemonAccount(resolveRun(command, args)))
	}
	root.AddCommand(resolve)
	root.AddCommand(privilegedServiceOperationCommand())
	root.AddCommand(platformInstallCommand())
	root.AddCommand(platformUninstallHelperCommand())
	configureShellCompletion(root)
	root.InitDefaultCompletionCmd()
	configureBashCompletion(root)
	groupRootCommands(root)
	enrichCommandHelp(root)
	installGroupCommandHandlers(root)
	return root
}

func addSendManagementCommands(root *cobra.Command) {
	destination := &cobra.Command{Use: "destination", Short: "Show the default transfer destination", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, args []string) error {
		ctx := actionContext(command, args)
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		sessionID, _ := command.Flags().GetString("session")
		var value api.TransferDestinationDefault
		if sessionID == "" {
			value, err = client.TransferDestinationDefault(ctx.Context)
		} else {
			value, err = client.TerminalSessionTransferDestination(ctx.Context, sessionID)
		}
		if err != nil {
			return friendlyCommandError(err)
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": value})
		}
		if !value.Configured || value.Machine == nil {
			fmt.Fprintln(command.OutOrStdout(), "No default transfer destination.")
			return nil
		}
		fmt.Fprintf(command.OutOrStdout(), "%s (%s)\n", value.Machine.Alias, value.Machine.ID)
		return nil
	}}
	destination.Flags().Bool("json", false, "print JSON")
	set := &cobra.Command{Use: "set <machine>", Short: "Set the default transfer destination", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
		ctx := actionContext(command, args)
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		machine, err := resolveUserMachine(ctx.Context, client, args[0])
		if err != nil {
			return friendlyCommandError(err)
		}
		sessionID, _ := command.Flags().GetString("session")
		var value api.TransferDestinationDefault
		if sessionID == "" {
			value, err = client.SetTransferDestinationDefault(ctx.Context, machine.ID)
		} else {
			value, err = client.SetTerminalSessionTransferDestination(ctx.Context, sessionID, machine.ID)
		}
		if err != nil {
			return friendlyCommandError(err)
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": value})
		}
		fmt.Fprintf(command.OutOrStdout(), "Default transfer destination: %s (%s)\n", machine.Alias, machine.ID)
		return nil
	}}
	set.Flags().Bool("json", false, "print JSON")
	clear := &cobra.Command{Use: "clear", Short: "Clear the default transfer destination", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, args []string) error {
		ctx := actionContext(command, args)
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		sessionID, _ := command.Flags().GetString("session")
		if sessionID == "" {
			err = client.ClearTransferDestinationDefault(ctx.Context)
		} else {
			err = client.ClearTerminalSessionTransferDestination(ctx.Context, sessionID)
		}
		if err != nil {
			return friendlyCommandError(err)
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": map[string]bool{"configured": false}})
		}
		fmt.Fprintln(command.OutOrStdout(), "Default transfer destination cleared.")
		return nil
	}}
	clear.Flags().Bool("json", false, "print JSON")
	destination.AddCommand(set, clear)
	destination.PersistentFlags().String("session", "", "terminal session ID for a session-specific destination")
	status := &cobra.Command{Use: "status <id>", Short: "Inspect a waiting send, or with --on a file transfer", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
		if isWaitingSend(command) {
			return showWaitingSend(command, args)
		}
		client, _, lease, err := transferClientForCommand(command, args)
		if err != nil {
			return err
		}
		defer lease.Close()
		manifest, err := client.Status(command.Context(), args[0])
		if err != nil {
			return err
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": manifest})
		}
		fmt.Fprintf(command.OutOrStdout(), "%s  %s  from %s to %s\n", manifest.TransferID, manifest.State, manifest.SourceMachineID, manifest.DestinationMachineID)
		return nil
	}}
	cancelTransfer := &cobra.Command{Use: "cancel <id>", Short: "Take back a waiting send, or with --on cancel a file transfer batch", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
		if isWaitingSend(command) {
			return cancelWaitingSend(command, args)
		}
		client, destination, lease, err := transferClientForCommand(command, args)
		if err != nil {
			return err
		}
		defer lease.Close()
		if err := client.Cancel(command.Context(), args[0]); err != nil {
			return err
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": map[string]any{"transfer_id": args[0], "state": "canceled", "destination_machine_id": destination.ID}})
		}
		fmt.Fprintf(command.OutOrStdout(), "%s: canceled\n", args[0])
		return nil
	}}
	list := &cobra.Command{Use: "list", Short: "List sends that wait for a machine or app, or with --on the file transfers to one", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, args []string) error {
		if isWaitingSend(command) {
			for _, flag := range []string{"session", "limit", "offset", "q", "state"} {
				if command.Flags().Changed(flag) {
					return localArgumentError("--" + flag + " needs --on: name the machine the files were sent to, for example `pb send list --on <machine>`")
				}
			}
			return listWaitingSends(command, args)
		}
		client, _, lease, err := transferClientForCommand(command, args)
		if err != nil {
			return err
		}
		defer lease.Close()
		sessionID, _ := command.Flags().GetString("session")
		limit, _ := command.Flags().GetInt("limit")
		offset, _ := command.Flags().GetInt("offset")
		query, _ := command.Flags().GetString("q")
		state, _ := command.Flags().GetString("state")
		page, err := client.ListPage(command.Context(), sessionID, limit, offset, query, state)
		if err != nil {
			return err
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": page})
		}
		writer := tabwriter.NewWriter(command.OutOrStdout(), 0, 4, 2, ' ', 0)
		writeTransfers(writer, page.Items)
		if err := writer.Flush(); err != nil {
			return err
		}
		if page.Pagination.NextOffset != nil {
			destination, _ := command.Flags().GetString("on")
			operands := []string{"--on", destination, "--offset", strconv.Itoa(*page.Pagination.NextOffset), "--limit", strconv.Itoa(limit)}
			if sessionID != "" {
				operands = append(operands, "--session", sessionID)
			}
			if query != "" {
				operands = append(operands, "--q", query)
			}
			if state != "" {
				operands = append(operands, "--state", state)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "Next page: pb send list %s\n", formatPreferenceArgs(operands))
			return err
		}
		return nil
	}}
	list.Flags().Int("limit", 50, "maximum transfers to return")
	list.Flags().Int("offset", 0, "continue at a transfer history offset")
	list.Flags().String("q", "", "filter by file basename or transfer ID")
	list.Flags().String("state", "", "filter by transfer state")
	for _, command := range []*cobra.Command{list, status, cancelTransfer} {
		command.Flags().String("on", "", "machine the files were sent to, by name or ID; without it, sends that wait for an offline machine or an approval")
		command.Flags().String("session", "", "terminal session ID for destination context")
		command.Flags().Bool("json", false, "print JSON")
	}
	root.AddCommand(destination, list, status, cancelTransfer)
}

// writeTransfers names who sent the files only where that is known: in this computer's own Inbox.
func writeTransfers(w io.Writer, items []filetransfer.Manifest) {
	named := slices.ContainsFunc(items, func(item filetransfer.Manifest) bool { return item.Sender != "" })
	header := "TRANSFER\tSTATE\tFILE\tDESTINATION"
	if named {
		header += "\tFROM"
	}
	fmt.Fprintln(w, header)
	for _, item := range items {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s", item.TransferID, item.State, item.Basename, item.DestinationMachineID)
		if named {
			fmt.Fprint(w, "\t"+item.Sender)
		}
		fmt.Fprintln(w)
	}
}

func transferClientForCommand(cobraCommand *cobra.Command, args []string) (transferHistory, api.UserMachine, io.Closer, error) {
	destinationRef, _ := cobraCommand.Flags().GetString("on")
	if strings.TrimSpace(destinationRef) == "" {
		return nil, api.UserMachine{}, nil, localArgumentError("--on is required: name the machine the files were sent to, for example `pb send list --on <machine>`")
	}
	ctx := actionContext(cobraCommand, args)
	backend, err := backendClient(ctx)
	if err != nil {
		return nil, api.UserMachine{}, nil, err
	}
	sourceMachineID, err := configuredMachineID()
	if err != nil {
		return nil, api.UserMachine{}, nil, err
	}
	destination, err := resolveUserMachine(ctx.Context, backend, destinationRef)
	if err != nil {
		return nil, api.UserMachine{}, nil, friendlyCommandError(err)
	}
	if destination.ID == sourceMachineID {
		// Files sent to this computer are copied into its own Inbox: the Inbox is the history.
		root, err := configuredInboxPath()
		if err != nil {
			return nil, api.UserMachine{}, nil, err
		}
		return thisComputerTransfers{root: root, machineID: sourceMachineID, userID: destination.OwnerAccount}, destination, noopCloser{}, nil
	}
	sessionID, _ := cobraCommand.Flags().GetString("session")
	// The server signs only a declared transfer. A history lookup moves no data, so it declares the smallest
	// automatic one; an undeclared request was refused as "pb too old" and shown as "server rejected the request".
	descriptor, err := backend.MachineFileTransferDescriptorForRequest(ctx.Context, destination.ID, sourceMachineID, sessionID, "", "", api.TransferDeclaration{Mode: "automatic", Bytes: 1})
	if err != nil {
		return nil, api.UserMachine{}, nil, friendlyCommandError(forTransferMachine(ctx.Context, backend, sessionID, destination.Alias, err))
	}
	target := &resolver.FileTransferTarget{Endpoint: descriptor.Endpoint, SourceMachineID: descriptor.SourceMachineID, DestinationMachineID: descriptor.DestinationMachineID, InitiatingUserID: descriptor.InitiatingUserID, Auth: resolver.AuthTarget{Method: descriptor.Auth.Method, Token: descriptor.Auth.Token, ExpiresAt: descriptor.Auth.ExpiresAt.UTC().Format(time.RFC3339Nano), ResourceID: descriptor.Auth.AccessSessionID}, Policy: descriptor.Policy}
	client, lease, err := installDependenciesOf(ctx.Context).transferClient(ctx.Context, target, destination, newIdempotencyKey())
	release := func() {
		if descriptor.Auth.AccessSessionID != "" {
			releaseTransferAccess(ctx.Context, backend, []string{descriptor.Auth.AccessSessionID})
		}
	}
	if err != nil {
		release()
		return nil, api.UserMachine{}, nil, err
	}
	return client, destination, transferCommandCloser{lease, release}, nil
}

type transferCommandCloser struct {
	lease   io.Closer
	release func()
}

func (c transferCommandCloser) Close() error {
	defer c.release()
	return c.lease.Close()
}

func openTransferCommandClient(ctx context.Context, target *resolver.FileTransferTarget, destination api.UserMachine, operationID string) (*filetransfer.NativeClient, io.Closer, error) {
	if target == nil || target.Auth.Method != "bearer" || target.Auth.ResourceID == "" || destination.EnvironmentID == "" || destination.InstallationGeneration <= 0 || destination.ID != target.DestinationMachineID || operationID == "" {
		return nil, nil, errors.New("server returned an invalid file transfer descriptor")
	}
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return nil, nil, err
	}
	local, err := localapi.NewClient(paths.SocketPath, time.Duration(config.PeerConnectTimeoutMilliseconds)*time.Millisecond)
	if err != nil {
		return nil, nil, err
	}
	return openNativeFileTransfer(ctx, local, destination.ID, destination.EnvironmentID, uint64(destination.InstallationGeneration), target, operationID)
}

func localFileTransferSenderFromEnvironment() (*filetransfer.LocalSender, error) {
	endpoint := strings.TrimSpace(os.Getenv("PAPERBOAT_FILE_TRANSFER_STAGING_ENDPOINT"))
	tokenPath := strings.TrimSpace(os.Getenv("PAPERBOAT_RUNTIME_AGENT_TOKEN_FILE"))
	if endpoint == "" && tokenPath == "" {
		return nil, nil
	}
	if endpoint == "" || !filepath.IsAbs(tokenPath) {
		return nil, errors.New("Paperboat host-local file transfer environment is invalid")
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.Path != "/v1/local-file-transfers" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("Paperboat host-local file transfer endpoint is invalid")
	}
	host, port, err := net.SplitHostPort(parsed.Host)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || port == "" {
		return nil, errors.New("Paperboat host-local file transfer endpoint is not loopback")
	}
	token, err := readRuntimeStateFile(tokenPath, 1024)
	if err != nil {
		return nil, fmt.Errorf("read Paperboat host-local file transfer token: %w", err)
	}
	value := strings.TrimSpace(string(token))
	clear(token)
	if len(value) < 32 || strings.ContainsAny(value, " \t\r\n") {
		return nil, errors.New("Paperboat host-local file transfer token is invalid")
	}
	return &filetransfer.LocalSender{Endpoint: endpoint, Token: value}, nil
}

func nativeFileTransferClient(ctx context.Context, local *localapi.Client, target resolver.ConnectInfo, operationID string) (*filetransfer.NativeClient, *localapi.FileTransferLease, error) {
	if ctx == nil || local == nil || target.TargetKind != "machine" || target.MachineID == "" || target.MachineGeneration == 0 || target.Terminal == nil || target.Terminal.EnvironmentID == "" || target.FileTransfer == nil || target.FileTransfer.Auth.ResourceID == "" || operationID == "" {
		return nil, nil, errors.New("native file transfer target is invalid")
	}
	if target.FileTransfer.SourceMachineID == target.FileTransfer.DestinationMachineID {
		// Connecting a computer to itself: the files are already there, so there is nothing to transfer.
		return nil, nil, nil
	}
	return openNativeFileTransfer(ctx, local, target.MachineID, target.Terminal.EnvironmentID, target.MachineGeneration, target.FileTransfer, operationID)
}

// openNativeFileTransfer is the one way pb connect and the transfer commands lease a daemon stream and build
// the native client over it.
func openNativeFileTransfer(ctx context.Context, local *localapi.Client, machineID, environmentID string, generation uint64, target *resolver.FileTransferTarget, operationID string) (*filetransfer.NativeClient, *localapi.FileTransferLease, error) {
	deadline := parseAuthExpiry(target.Auth.ExpiresAt)
	lease, err := local.PrepareFileTransfer(ctx, fileTransferLeaseRequest(machineID, environmentID, generation, operationID, target.Auth.Token, target.Auth.ResourceID, deadline, target.Policy, api.TransferDeclaration{}))
	if err != nil {
		return nil, nil, err
	}
	client, err := filetransfer.NewNativeClient(target.Endpoint, filetransfer.Auth{Token: target.Auth.Token, ExpiresAt: deadline}, filetransfer.Binding{SourceMachineID: target.SourceMachineID, DestinationMachineID: target.DestinationMachineID, InitiatingUserID: target.InitiatingUserID}, lease.OpenTransferStream)
	if err != nil {
		_ = lease.Close()
		return nil, nil, err
	}
	if target.Policy.DeliveryTimeoutSeconds > 0 {
		client.DeliveryTimeout = time.Duration(target.Policy.DeliveryTimeoutSeconds) * time.Second
	}
	return client, lease, nil
}

// automaticTransferLimits bounds an Automatic send before any network call: one
// send totals at most 2,000,000,000 bytes, every file of it included.
var automaticTransferLimits = filetransfer.Limits{MaxFileBytes: api.AutomaticTransferLimit, MaxBatchFiles: filetransfer.DefaultMaxBatchFiles, MaxBatchBytes: api.AutomaticTransferLimit}

func fileTransferLimits(target *resolver.FileTransferTarget) filetransfer.Limits {
	if target == nil {
		return automaticTransferLimits
	}
	maxFile, maxBatch := target.Policy.Bounds()
	return filetransfer.Limits{MaxFileBytes: maxFile, MaxBatchFiles: target.Policy.MaxBatchFiles, MaxBatchBytes: maxBatch}
}

func descriptorFileTransferPolicy(target *resolver.FileTransferTarget) filetransfer.Policy {
	if target == nil {
		return filetransfer.Policy{}
	}
	policy := target.Policy
	return filetransfer.Policy{Revision: policy.Revision, MaxBatchFiles: policy.MaxBatchFiles, MaxConcurrentTransfers: policy.MaxConcurrentTransfers, RetentionSeconds: policy.RetentionSeconds, DeliveryTimeoutSeconds: policy.DeliveryTimeoutSeconds, MaxPendingSpoolBytes: policy.MaxPendingSpoolBytes}
}

// subcommandOwnsVersionFlag reports whether the invoked subcommand defines its own --version
// (such as pb policy get --version N), which then is not the root's version request.
func subcommandOwnsVersionFlag(root *cobra.Command, args []string) bool {
	target, _, err := root.Find(args)
	return err == nil && target != root && target.LocalNonPersistentFlags().Lookup("version") != nil
}

// observeSSHFailure records ssh's own failure, not the exit status of what ran over it.
func observeSSHFailure(ctx context.Context, reporter *errorreport.Reporter, component, operation string, err error) {
	var exited managedssh.NativeExitError
	var launch managedssh.NativeLaunchError
	if errors.As(err, &launch) || errors.As(err, &exited) && exited.Code == 255 {
		reporter.ObserveFailure(ctx, component, operation, "ssh_exit", "managed_ssh_failed", err)
	}
}

// capturesSetupFailure reports whether a terminal failure of an install/sign-in/pairing command is sent as an
// exception. These print a support reference the user is told to share; an observed-only failure left that reference
// with no GlitchTip event, so support could not see why the
// computer was not added. Admission and flood limits still bound the volume.
func capturesSetupFailure(kind commandFailureKind, operation string, owner error) bool {
	if kind != commandOperational && kind != commandDeadline && kind != commandRejected {
		return false
	}
	// A command's own refusal already says what happened and what to do. A failed
	// update verification is a failure worded as a refusal, so it is still sent.
	if refusal, ok := owner.(commandRejection); ok && refusal.reason != commandRejectUpdateVerification {
		return false
	}
	if failure, ok := owner.(*hostruntimecmd.CommandFailure); ok && hostruntimecmd.SudoRefused(failure) {
		return false
	}
	// The service not running, or the command needing another account: the refusal says what to do.
	if refusal, ok := owner.(*adminclient.Refusal); ok && (errors.Is(refusal, adminapi.ErrUnavailable) || errors.Is(refusal, adminapi.ErrRoleRequired)) {
		return false
	}
	return setupOperation(operation)
}

// failureCause is why a command failed, beside a public message that does not carry it. Only pb install and the
// internal service children get it: a
// child's stderr is its own protected log (host.log, sessions.log), so the cause survives a diagnostics store that
// cannot be written. Other commands keep
// their causes out of terminal and JSON output, which may hold private paths and payloads. shown: the privileged
// step already printed it on this terminal.
func failureCause(kind commandFailureKind, operation string, internal bool, err error) (cause string, shown bool) {
	if operation != "install" && !internal {
		return "", false
	}
	if cause, shown := hostruntimecmd.FailureCause(err); cause != "" {
		return cause, shown
	}
	if internal && kind == commandUnexpected {
		return causetext.Text(err), false
	}
	return "", false
}

// internalCommand reports a hidden or `__*` command in the chain: an entry point a service or helper runs, never a
// person at a terminal.
func internalCommand(command *cobra.Command) bool {
	for current := command; current != nil && current.HasParent(); current = current.Parent() {
		if current.Hidden || strings.HasPrefix(current.Name(), "__") {
			return true
		}
	}
	return false
}

// withGenericCause adds the failed step and cause class (fixed vocabulary from the fault projection, never error
// text) to the generic line of an install/sign-in/pairing failure.
func withGenericCause(message string, fault errorreport.Fault) string {
	if fault.Operation == "" || !strings.HasPrefix(message, "The command did not finish.") {
		return message
	}
	detail := "pb " + fault.Operation + " failed"
	if fault.Stage != "" && fault.Stage != "command" && fault.Stage != "unknown" {
		detail += " at " + strings.ReplaceAll(fault.Stage, "_", " ")
	}
	if fault.Cause != "" && fault.Cause != "internal" {
		detail += " (" + strings.ReplaceAll(fault.Cause, "_", " ") + ")"
	}
	return strings.Replace(message, "The command did not finish.", "The command did not finish: "+detail+".", 1)
}
