// pbh installs and manages a local, account-agnostic Paperboat data-plane node.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/proxycert"
	"github.com/pinksaucepasta/paperboat/helper/internal/report"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfupdate"
	_ "github.com/pinksaucepasta/paperboat/relay/reportcause"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/tufroot"
)

var version = "development"

// commit is the 40-hex source commit, set by deploy/package-selfhost.sh; empty in a local build.
var commit string

func versionLine() string {
	if commit == "" {
		return "pbh " + version
	}
	return "pbh " + version + " (revision " + commit + ")"
}

// Official helper packages receive the configured address endpoint at build time.
var defaultAddressURL string

// defaultReleaseURL is Paperboat's signed release feed (https://HOST/tuf), where every pbh gets its updates.
var defaultReleaseURL string

const defaultState = "/var/lib/paperboat-selfhost"
const defaultBinaries = "/usr/local/lib/paperboat-selfhost"

func main() {
	useOwnEnvironment()
	// pbh's own events name its node the way its relay, edge and server do (containers.NodeName).
	if name := containers.NodeName(defaultState); name != "" {
		_ = os.Setenv(reporting.NodeNameEnv, name)
	}
	reporter, err := reporting.NewOrDisabled("paperboat-selfhost")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error reporting is off:", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx = reporting.WithSupportReference(ctx, reporting.Reference())
	// The error limits survive a restart beside the installation's state (in memory only when that directory is
	// missing or not writable), so a crash-looping service gets no fresh allowance.
	reporter.PersistFloodState(filepath.Join(defaultState, reporting.FloodStateFile))
	// Error records become events too; the log output itself is unchanged.
	logging.SetDefault()
	stopLogReports := logging.Start(reporter)
	reportGoroutinePanics(ctx, reporter)
	code := execute(ctx, reporter, os.Args[1:], os.Stdout, os.Stderr)
	safego.Hold() // a goroutine's panic is being reported with this reporter, and ends the process
	stop()
	stopLogReports()
	reporter.Close()
	safego.Hold()
	os.Exit(code)
}

// reportGoroutinePanics reports a panic in a long-lived goroutine (the self-host supervisor's, see safego). The panic
// then ends the process as it always did, printing its own stack.
func reportGoroutinePanics(ctx context.Context, reporter *reporting.Reporter) {
	safego.SetReporter(func() {
		fault := reporter.CaptureFailure(ctx, "process_panic", reporting.PanicFailure{})
		if fault.CorrelationID != "" {
			fmt.Fprintf(os.Stderr, "pbh stopped after an internal process panic; support reference %s\n", fault.CorrelationID)
		}
	}, reporter.CloseContext)
}
func execute(ctx context.Context, reporter *reporting.Reporter, args []string, out, diagnostic io.Writer) (code int) {
	args, debug = takeDebug(args)
	debug = debug || pbhSetting(installation.Debug) == "1"
	defer func() {
		if recover() != nil {
			fault := reporter.CaptureFailure(ctx, "process_panic", reporting.PanicFailure{})
			fmt.Fprintf(diagnostic, "pbh stopped (%s); support reference %s\n", fault.Cause, fault.SupportReference)
			code = 2
		}
	}()
	if !serviceCommand(args) && !debug {
		reporter.DiscardLocalFaults()
	}
	observe := func(ctx context.Context, definition string, err error) {
		observeSelfhost(ctx, reporter, definition, err)
		reportChildExit(diagnostic, ctx, definition, err)
	}
	if err := runObserved(ctx, args, out, observe); err != nil {
		var child elevatedExit
		if errors.As(err, &child) {
			return int(child)
		}
		var mistyped usageError
		if errors.As(err, &mistyped) {
			fmt.Fprintf(diagnostic, "pbh: %s\n", mistyped.Error())
			return usageExitCode
		}
		fault := reporter.CaptureFailure(withServerReference(ctx, err), "selfhost_command", err)
		code := 1
		if errors.As(err, new(servedError)) {
			code = servedExitCode
		} else if errors.As(err, new(skewRefusal)) {
			code = skewRefusedExitCode
		}
		// A refusal carries no underlying error: its message is everything there is to say.
		switch err.(type) {
		case commandError, skewRefusal:
			fmt.Fprintf(diagnostic, "pbh: %s\n", err.Error())
			return code
		}
		message := "operation failed; state retained for retry"
		var owned commandError
		if errors.As(err, &owned) {
			message = owned.Error()
		}
		fmt.Fprintf(diagnostic, "pbh: %s (%s); support reference %s\n", message, fault.Cause, fault.SupportReference)
		return code
	}
	return 0
}

// withServerReference makes the reference the server answered a failed request under the one this failure is
// reported and shown with, so the shown reference, GlitchTip's and the server's stored one are the same.
func withServerReference(ctx context.Context, err error) context.Context {
	return reporting.WithSupportReference(ctx, containers.RequestReference(err))
}

// shown is err's text for a place that prints a failed server request itself (main prints the reference of the errors
// it receives): the reference the server answered under goes with it, so the printed line can be found in the
// server's reports.
func shown(err error) string {
	if reference := containers.RequestReference(err); reference != "" {
		return err.Error() + " (support reference " + reference + ")"
	}
	return err.Error()
}

// observeSelfhost records a self-host failure. A runtime child (relay, edge) that keeps exiting is one event per
// streak; nil for selfhost_child is a child that stayed up (relay/selfhost supervise) and ends the streak.
func observeSelfhost(ctx context.Context, reporter *reporting.Reporter, definition string, err error) {
	ctx = withServerReference(ctx, err)
	switch {
	case definition != "selfhost_child":
		reporter.ObserveFailure(ctx, definition, err)
	case err == nil:
		reporter.RecoverStreak("", definition)
	default:
		reporter.FailStreak(ctx, "", definition, err)
	}
}

// reportChildExit writes the stopped runtime container's last output line next
// to its selfhost_child_failed record, which carries only the cause code.
func reportChildExit(w io.Writer, ctx context.Context, definition string, err error) {
	var exit *containers.ChildExit
	if definition != "selfhost_child" || !errors.As(err, &exit) {
		return
	}
	reference := reporting.SupportReference(ctx)
	if reference == "" {
		reference = reporting.Reference()
	}
	fmt.Fprintf(w, "pbh: selfhost_child_failed support reference %s; last output %q\n", reference, exit.LastLine)
}

func run(ctx context.Context, args []string, out io.Writer) error {
	return runObserved(ctx, args, out, nil)
}
func runObserved(ctx context.Context, args []string, out io.Writer, observe func(context.Context, string, error)) error {
	if len(args) == 0 {
		if isTerminal(os.Stdin) {
			return setupCommand(ctx, nil, out)
		}
		return usage("without a terminal, name a command: pbh install, pbh apply, pbh admin link, pbh selfhost code, pbh status, pbh doctor, pbh logs or pbh restart [" + partWords + "], or pbh uninstall (pbh help lists every command)")
	}
	switch args[0] {
	case "check-host":
		fs := flag.NewFlagSet("check-host", flag.ContinueOnError)
		addJoinFlags(fs)
		ca := fs.String("control-ca", "", "CA certificate file for a private control plane (default: public roots)")
		if done, err := parseFlags(fs, args[1:], out); done {
			return err
		}
		if fs.NArg() != 0 {
			return usage("unexpected check-host arguments")
		}
		if _, err := lineProxy(fs); err != nil {
			return err
		}
		if err := containers.CheckHost(); err != nil {
			return fmt.Errorf("%w: %w", commandError("unsupported self-host operating system"), err)
		}
		fmt.Fprintln(out, "Supported self-host operating system and architecture.")
		if err := notWithdrawn(ctx, out); err != nil {
			return err
		}
		api, token, err := joinLine(fs)
		if err != nil {
			return err
		}
		if strings.HasPrefix(token, containers.MainCodePrefix) {
			parts, err := containers.CodeParts(ctx, api, *ca, token)
			if err != nil {
				return joinError(err)
			}
			return runnable(parts, false)
		}
		joiner, err := joinerFromFlags(fs)
		if err != nil || joiner == nil {
			return err
		}
		_, err = joiner.Target(ctx) // an install line that cannot be used changes nothing here
		return joinError(err)
	case "version", "--version":
		fmt.Fprintln(out, versionLine())
		return nil
	case "install":
		return install(ctx, args[1:], out)
	case "setup":
		return setupCommand(ctx, args[1:], out)
	case "apply":
		return applyCommand(ctx, args[1:], out)
	case "restore":
		return restoreCommand(ctx, args[1:], out)
	case "admin":
		return adminCommand(ctx, args[1:], out)
	case "maintenance":
		return maintenanceCommand(ctx, args[1:], out)
	case "selfhost":
		if len(args) < 2 || args[1] != "code" {
			return usage("use pbh selfhost code")
		}
		fs := flag.NewFlagSet("selfhost code", flag.ContinueOnError)
		dir := fs.String("state-dir", defaultState, "installation state directory")
		if done, err := parseFlags(fs, args[2:], out); done {
			return err
		}
		if fs.NArg() != 0 {
			return usage("unexpected arguments")
		}
		if os.Geteuid() != 0 && *dir == defaultState {
			return elevated(ctx, args, out)
		}
		code, address, expires, err := selfhost.CreateCode(*dir)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Claim address: %s\nSelf-host code: %s\nExpires: %s\nPaste the address and code into the admin panel, Enrol a node.\n", address, code, expires.UTC().Format(time.RFC3339))
		return nil
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		dir := fs.String("state-dir", defaultState, "installation state directory")
		if done, err := parseFlags(fs, args[1:], out); done {
			return err
		}
		if fs.NArg() != 0 {
			return usage("unexpected arguments")
		}
		return serve(ctx, *dir, out, observe)
	case "help", "--help", "-h":
		fmt.Fprint(out, topHelp)
		return nil
	case "status":
		if len(args) > 1 {
			if isHelpFlag(args[1]) {
				fmt.Fprintf(out, "pbh status: %s\n", commandHelp["status"])
				return nil
			}
			return usage("status accepts no arguments")
		}
		cmd := exec.CommandContext(ctx, "systemctl", "status", "--no-pager", "paperboat-selfhost.service")
		cmd.Stdout = out
		cmd.Stderr = out
		return cmd.Run()
	case "doctor":
		return doctor(ctx, args[1:], out)
	case "update-task":
		return updateTask(ctx, args[1:], out)
	case "update-settle":
		return updateSettle(ctx, args[1:], out)
	case "update-apply":
		return updateApply(ctx, args[1:], out)
	case "logs":
		return logsCommand(ctx, args[1:], out)
	case "journal":
		return journalCommand(ctx, args[1:], out)
	case "restart":
		return restartCommand(ctx, args[1:], out)
	case "update":
		return updateCommand(ctx, args[1:], out)
	case "uninstall":
		return uninstall(ctx, args[1:], out)
	case "database": // cron runs this (the backup schedule), so help does not list it
		return database.RunScheduled(ctx, out, version, args[1:])
	default:
		if strings.HasPrefix(args[0], "-") {
			return usage("unknown flag " + args[0] + "; run pbh help")
		}
		return usage("unknown command; run pbh help")
	}
}

// notWithdrawn is the installer's question about the release it has just downloaded: the signed list says whether it may still be used.
func notWithdrawn(ctx context.Context, out io.Writer) error {
	feed, err := defaultFeed()
	if err != nil || !releaseindex.IsVersion(version) {
		return nil // a development build is in no list
	}
	cache, err := os.MkdirTemp("", "pbh-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cache)
	feed.client.Timeout = 15 * time.Second
	err = selfupdate.Permitted(ctx, feed.url, tufroot.TrustedRoot, cache, version, runtime.GOARCH, feed.client)
	if errors.Is(err, selfupdate.ErrWithdrawn) {
		return withMessage("Paperboat "+version+" was withdrawn, so it is not installed. Leave out PB_VERSION to get the newest one", err)
	}
	if err != nil { // the package's own signature is checked already
		fmt.Fprintf(out, "Could not check whether %s was withdrawn: %s\n", version, err)
	}
	return nil
}

func install(ctx context.Context, args []string, out io.Writer) (err error) {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.Bool("relay", false, "run a relay (the default)")
	fs.Bool("edge", false, "run an edge for tunnels")
	fs.Bool("both", false, "run a relay and an edge")
	fs.String("endpoint-host", "", "public IP or DNS name (auto-detected when omitted)")
	fs.String("name", "", "installation name")
	fs.String("region", defaultRegion, "where users see this server; add more servers with the same region to spread load and replace machines without downtime (asked on a terminal when omitted)")
	fs.String("failure-domain", "", "independent failure domain (defaults to endpoint host)")
	fs.String("claim-listen", fmt.Sprintf("[::]:%d", edgeports.Claim), "local claim HTTPS listen address; its host is also where the relay and edge listen ([::] is IPv4 and IPv6, 0.0.0.0 IPv4 only)")
	fs.String("preview-domain", "", "preview base domain")
	fs.String("tunnel-domain", "", "durable tunnel base domain")
	fs.String("runtime-domain", "", "runtime base domain")
	fs.Bool("browser-access", true, "let browsers sign in to private tunnels through the console (on by default for a new install; turn off with --browser-access=false; an existing install keeps its setting)")
	fs.String("control-ca", "", "CA certificate file for a private control plane (default: public roots)")
	addSentryFlags(fs)
	addJoinFlags(fs)
	dir := fs.String("state-dir", defaultState, "protected installation directory")
	noService := fs.Bool("no-service", false, "initialize without systemd (isolated testing)")
	relayImage := fs.String("relay-image", "", "relay container image (default: this release's own)")
	edgeImage := fs.String("edge-image", "", "edge container image (default: this release's own)")
	if done, err := parseFlags(fs, args, out); done {
		return err
	}
	if fs.NArg() != 0 {
		return usage("unexpected install arguments")
	}
	if _, err := selectedMode(fs); err != nil {
		return err
	}
	if err := containers.CheckHost(); err != nil {
		return fmt.Errorf("%w: %w", commandError("unsupported self-host operating system"), err)
	}
	if !*noService && os.Geteuid() != 0 {
		return elevated(ctx, append([]string{"install"}, args...), out)
	}
	if !*noService && *dir != defaultState {
		return commandError("system service requires default state directory")
	}
	if containers.ServerInstalled(*dir) {
		return commandError("this machine runs Paperboat from " + settingsPath + ": change the file and run pbh apply")
	}
	if !*noService {
		if err := servicePackageReady(filepath.Join(defaultBinaries, "pbh")); err != nil {
			return err
		}
	}
	proxy, err := lineProxy(fs)
	if err != nil {
		return err
	}
	if !*noService {
		if err := keepProxy(proxy, out); err != nil {
			return err
		}
	}
	if err := releaseImages(map[string]*string{"relay": relayImage, "edge": edgeImage}); err != nil {
		return err
	}
	images := containers.Images{Relay: *relayImage, Edge: *edgeImage}
	if api, token, err := joinLine(fs); err != nil {
		return err
	} else if strings.HasPrefix(token, containers.MainCodePrefix) {
		return installMachine(ctx, fs, *dir, api, token, images, *noService, out)
	}
	if _, err := containers.LoadMachine(*dir); !errors.Is(err, os.ErrNotExist) {
		return commandError("this machine runs Paperboat from " + settingsPath + ": change the file and run pbh apply")
	}
	sentry, err := sentryFromFlags(fs)
	if err != nil {
		return err
	}
	joiner, err := joinerFromFlags(fs)
	if err != nil {
		return err
	}
	if joiner != nil {
		if err := prepareJoin(ctx, joiner, fs, *dir); err != nil {
			return err
		}
	}
	enable, err := selectedMode(fs)
	if err != nil {
		return err
	}
	c, existing, err := existingInstallConfig(*dir, fs)
	if err != nil {
		return err
	}
	if existing {
		enable = installationMode(c)
	}
	region := ""
	if !existing {
		if region, err = installRegion(fs, os.Stdin, out, isTerminal(os.Stdin)); err != nil {
			return err
		}
	}
	// A first install that fails before its runtime starts leaves no state
	// behind; once the runtime is installed, failures keep the installation.
	fresh := !existing
	defer func() {
		if fresh && err != nil {
			// Join only a real second failure: a refusal stays the error it is.
			if discard := discardFreshInstall(*dir); discard != nil {
				err = errors.Join(err, discard)
			}
		}
	}()
	selected := strings.Split(strings.ReplaceAll(enable, "both", "relay,tunnel"), ",")
	for _, capability := range selected {
		if _, err := images.Image(capability); err != nil {
			return fmt.Errorf("%w: %w", commandError("configure the selected runtime image; use the release installer"), err)
		}
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return commandError("Docker is required; run the self-host installer first")
	}
	// Before anything is installed: pbh doctor fails a node without the per-address limits, so install refuses it too.
	if !*noService && slices.Contains(selected, "tunnel") {
		if err := requireNft(); err != nil {
			return err
		}
	}
	if !*noService {
		if err := ensureRuntimeImages(ctx, images, selected, out); err != nil {
			return err
		}
	}
	if !existing {
		c, err = freshInstallConfig(ctx, fs, enable, region)
		if err != nil {
			return err
		}
		if err := checkClaimListen(c.Listen); err != nil {
			return err
		}
		if notice := browserAccessNotice(c); notice != "" {
			fmt.Fprintln(out, notice)
		}
		if c, err = stageInstallFiles(*dir, fs, c); err != nil {
			return err
		}
	}
	if !*noService {
		// Before the containers start, so they log to the journal it sizes.
		if _, err := containers.SetupJournal(ctx, pbhSetting, out); err != nil {
			return commandError("the log size setting is invalid: " + err.Error() + "; fix it and rerun pbh install")
		}
	}
	if err := selfhost.Initialize(*dir, c); err != nil {
		return err
	}
	if _, err := containers.WriteProxyEnvironment(*dir, containers.ProxyEnvironment(pbhSetting)); err != nil {
		return err
	}
	if err := sentry.apply(*dir); err != nil {
		return err
	}
	if err := installRuntimeImages(ctx, *dir, c, images, *noService); err != nil {
		return err
	}
	fresh = false
	if !*noService {
		if err := setupHostNetwork(ctx, execCommander, defaultHostPaths(*dir), out, c); err != nil {
			return err
		}
	}
	ready, err := selfhost.RuntimeReady(*dir)
	if err != nil {
		return err
	}
	if ready && joiner != nil {
		fmt.Fprintln(out, "This server is added. The console shows it, and there you choose what it runs.")
		return nil
	}
	if ready {
		fmt.Fprintln(out, "Paperboat self-host service installed; existing ownership and runtime configuration preserved.")
		return nil
	}
	if joiner != nil {
		return completeJoin(ctx, joiner.Add, *dir, "This server is added. The console shows it, and there you choose what it runs.", out)
	}
	fmt.Fprintln(out, "Paperboat self-host installed. No account or workspace is assigned yet.")
	return run(ctx, []string{"selfhost", "code", "--state-dir", *dir}, out)
}

// serve runs the installation. A claim address already in use is reported by
// name, because the service journal is the only place the operator will look.
func serve(ctx context.Context, dir string, out io.Writer, observe func(context.Context, string, error)) error {
	go followInstallation(ctx, dir, out)
	go func() {
		defer safego.Report()
		reportMachine(ctx, dir, out)
	}()
	go func() {
		defer safego.Report()
		keepProxyCertificate(ctx, dir, out)
	}()
	server := func() error { return containers.ServeServer(ctx, dir, out) }
	node := func() error { return serveNode(ctx, dir, out, observe) }
	_, machine := containers.LoadMachine(dir)
	switch {
	case !containers.ServerInstalled(dir) && !nodeInstalled(dir) && machine == nil: // it only watches
		<-ctx.Done()
		return nil
	case !containers.ServerInstalled(dir):
		return node()
	case !nodeInstalled(dir):
		return server()
	}
	return serveBoth(ctx, dir, out, observe, server, node)
}

// reportMachine tells the installation's server how this machine does, from the moment it has joined. A failure here only costs
// the report.
func reportMachine(ctx context.Context, dir string, out io.Writer) {
	for ctx.Err() == nil {
		m, err := containers.LoadMachine(dir)
		if err == nil && len(m.Parts) > 0 {
			client, err := m.Client(dir, 30*time.Second)
			if err != nil {
				fmt.Fprintf(out, "this machine reports nothing to %s: %s\n", m.ServerURL, err)
				return
			}
			report.Run(ctx, report.Options{MachineID: m.ID, Key: m.Key, ServerURL: m.ServerURL, Client: client, Parts: m.Parts, Version: version, StateDir: dir, Out: out})
			return
		}
		pause(ctx, joinedPoll)
	}
}

// keepProxyCertificate has the server make and renew the certificate of this machine's HTTPS proxy over DNS, so no port has to be
// open to the internet. Only the server's machine has a proxy.
func keepProxyCertificate(ctx context.Context, dir string, out io.Writer) {
	if c, err := containers.LoadServerConfig(dir); err != nil || c.TLS != containers.TLSACME {
		return // ServeServer says what is wrong with the configuration
	}
	for ctx.Err() == nil {
		m, err := containers.LoadMachine(dir)
		if err != nil || len(m.Parts) == 0 {
			pause(ctx, joinedPoll)
			continue
		}
		client, err := m.Client(dir, 30*time.Second)
		if err != nil {
			fmt.Fprintf(out, "this machine gets no certificate from %s: %s\n", m.ServerURL, err)
			return
		}
		said := ""
		_ = (&proxycert.Keeper{Dir: containers.ProxyCertificateDir(dir), Server: m.ServerURL, Client: client, MachineID: m.ID, Key: m.Key,
			Changed: func(ctx context.Context) error { return containers.LoadProxyCertificate(ctx, dir) },
			Failed: func(err error) {
				if err.Error() != said { // it tries again every minute
					said = err.Error()
					fmt.Fprintln(out, "The HTTPS proxy's certificate:", said)
				}
			}}).Run(ctx)
	}
}

// joinedPoll is how soon a machine that has just joined starts to report.
const joinedPoll = 5 * time.Second

func nodeInstalled(dir string) bool {
	_, err := selfhost.ReadConfig(dir)
	return !errors.Is(err, os.ErrNotExist)
}

// partRetry is how long a part that stopped waits before it starts again, as RestartSec for a service with one part.
var partRetry = 3 * time.Second

// serveBoth runs the server and the node of one machine. Each is started again on its own when it stops, so a server that
// fails does not cut the tunnels, nor the other way round. The node starts once the server has: its edge asks the server first.
func serveBoth(ctx context.Context, dir string, out io.Writer, observe func(context.Context, string, error), server, node func() error) error {
	began := time.Now()
	keep := func(name string, run func() error) {
		defer safego.Report()
		for ctx.Err() == nil {
			if err := run(); err != nil && ctx.Err() == nil {
				fmt.Fprintf(out, "the %s stopped and is started again: %s\n", name, shown(err))
				if observe != nil {
					observe(ctx, "selfhost_command", err)
				}
			}
			pause(ctx, partRetry)
		}
	}
	var parts sync.WaitGroup
	parts.Go(func() { keep("server", server) })
	parts.Go(func() {
		for ctx.Err() == nil {
			status, err := containers.ReadServerStatus(dir)
			if err == nil && !status.At.Before(began) && status.State != "starting" {
				break
			}
			pause(ctx, partRetry/3)
		}
		keep("node", node)
	})
	parts.Wait()
	return nil
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func serveNode(ctx context.Context, dir string, out io.Writer, observe func(context.Context, string, error)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	containers.RemoveStaleLogins()
	reapplyHostFirewall(ctx, execCommander, defaultHostPaths(dir), out)
	roles := make(chan struct{}, 1)
	go updateLoop(ctx, dir, out, roles)
	err := containers.Serve(ctx, dir, version, out, roles, observe)
	if errors.Is(err, syscall.EADDRINUSE) {
		if c, readErr := selfhost.ReadConfig(dir); readErr == nil {
			return claimListenError(c.Listen, err)
		}
	}
	return err
}

func publicAddress(ctx context.Context) (string, error) {
	addressURL := pbhSetting(installation.AddressURL)
	if addressURL == "" {
		addressURL = defaultAddressURL
	}
	if addressURL == "" {
		return "", commandError("public address detection is not configured; use --endpoint-host DNS-or-IP")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addressURL, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %w", commandError("could not detect public address; rerun with --endpoint-host DNS-or-IP"), err)
	}
	defer resp.Body.Close()
	var v struct {
		Address string `json:"address"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&v) != nil || net.ParseIP(v.Address) == nil {
		return "", commandError("could not detect public address; rerun with --endpoint-host DNS-or-IP")
	}
	return v.Address, nil
}

// servicePackageReady proves the release installer placed the runtime binary
// that the systemd unit executes. Install checks it before writing any state.
func servicePackageReady(binary string) error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return fmt.Errorf("%w: %w", commandError("systemd is required for automatic service startup"), err)
	}
	return servicePackageBinary(binary)
}

func servicePackageBinary(binary string) error {
	info, err := os.Stat(binary)
	if err != nil {
		return fmt.Errorf("%w: %w", commandError(fmt.Sprintf("the self-host package is missing %s; install with the release installer, which places pbh there, then rerun", binary)), err)
	}
	if !info.Mode().IsRegular() {
		return commandError(fmt.Sprintf("%s is not a regular file; reinstall with the release installer", binary))
	}
	return nil
}

// serviceStopTimeout is systemd's TimeoutStopSec: pbh's own stop removes the edge container, whose drain takes up to
// containers.StopTimeout; 15 s killed pbh mid-drain.
const serviceStopTimeout = containers.StopTimeout + 15*time.Second

// Tests replace these: the unit file's path and the systemctl runner.
var (
	serviceUnitFile            = "/etc/systemd/system/paperboat-selfhost.service"
	systemctlCommand commander = systemctlCommander
)

// restartService starts the service with what is installed now. The relay and the edge of a claimed node on this machine keep
// running meanwhile and the next service adopts them: through the edge people reach the console.
func restartService(ctx context.Context, dir string) error {
	if ready, _ := selfhost.RuntimeReady(dir); ready {
		images, err := containers.LoadImages(dir)
		if err != nil {
			return err
		}
		if _, err := containers.PrepareHandoff(ctx, dir, images); err != nil {
			return err
		}
	}
	err := installService(ctx)
	if err != nil {
		err = errors.Join(err, containers.ClearHandoff(dir))
	}
	return err
}

func installService(ctx context.Context) error {
	service := `[Unit]
Description=Paperboat
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/lib/paperboat-selfhost/pbh serve
Restart=on-failure
RestartSec=3
TimeoutStopSec=` + strconv.Itoa(int(serviceStopTimeout/time.Second)) + `
KillMode=control-group
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/paperboat-selfhost

[Install]
WantedBy=multi-user.target
`
	if err := os.WriteFile(serviceUnitFile, []byte(service), 0644); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, serviceCommandTimeout)
	defer cancel()
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "paperboat-selfhost.service"}, {"restart", "paperboat-selfhost.service"}} {
		if _, err := systemctlCommand(bounded, "systemctl", args...); err != nil {
			return fmt.Errorf("%w: %w", commandError("systemd configuration failed; state preserved for retry"), err)
		}
	}
	return nil
}

// commandError text is authored at the command boundary; external error text
// is retained for typed consumers and never reused for public diagnostics.
type commandError string

func (e commandError) Error() string { return string(e) }
