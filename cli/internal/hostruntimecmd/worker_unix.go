//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/freeze"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

type hostdHost interface {
	StartHostd(context.Context) error
	ShutdownHostd(context.Context) error
	WorkloadStatus() hostdproto.WorkloadStatus
	UpdateGate() hostdproto.UpdateGateHandler
	OpenSSHStreams(context.Context) (int, error)
}

// hostdBridge is a host that serves the workloads bridge on hostd's workloads socket (hostruntime.ProcessOwner).
type hostdBridge interface {
	BindLifecycle(endpoint string, token []byte, fence func() hostdproto.Status, acquire func(string, uint64) (func(), error))
	StartBridge(context.Context) error
}

type hostdHostFactory func(context.Context, string, func(string) string) (hostdHost, error)

var newProductionOwner = hostruntime.NewProductionOwner

type hostdWorkerFactory func(context.Context, workerStartRequest) (workerProcess, error)

// RunHostChildHostd starts hostd-owned workloads first, then the worker as a same-user child process
// (pb daemon __host worker). It returns when ctx ends or a part fails; the host child then exits and paperboatd
// restarts it.
func RunHostChildHostd(ctx context.Context, output io.Writer, config HostChildHostd) error {
	return runHostdWith(ctx, output, config,
		func(ctx context.Context, version string, environ func(string) string) (hostdHost, error) {
			return newProductionOwner(ctx, version, environ)
		},
		func(ctx context.Context, request workerStartRequest) (workerProcess, error) {
			return (nativeWorkerStarter{}).Start(ctx, request)
		},
	)
}

func runHostdWith(ctx context.Context, output io.Writer, config HostChildHostd, newHost hostdHostFactory, startWorker hostdWorkerFactory) (resultErr error) {
	if newHost == nil || startWorker == nil {
		return errors.New("hostd requires lifecycle factories")
	}
	socket, stateDir, executable, token := config.Socket, config.StateDir, config.Executable, config.Token
	if !filepath.IsAbs(socket) || !filepath.IsAbs(stateDir) || !filepath.IsAbs(executable) || len(token) != 32 {
		return errors.New("hostd requires fixed socket, state, and active runtime paths and a capability token")
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	notifier, err := service.NewProcessNotifier()
	if err != nil {
		return err
	}
	if err := notifier.Starting(); err != nil {
		return err
	}
	// A stop signal (OS shutdown, uninstall, a service stop) is a goodbye: the worker's final observation says so.
	// The marker is cleared here so a crash never leaves the next start saying goodbye.
	goodbyePath := filepath.Join(stateDir, hostdproto.GoodbyeFile)
	if err := errors.Join(hostdproto.ClearGoodbye(goodbyePath), os.Setenv(hostruntime.GoodbyeFileEnv, goodbyePath)); err != nil {
		return err
	}
	listeners := &hostdListeners{socket: socket}
	defer func() { resultErr = errors.Join(resultErr, listeners.close()) }()
	handoverSecret, err := handoverToken(stateDir)
	if err != nil {
		return err
	}
	handover, err := listeners.dialHandover(ctx, handoverSecret)
	if err != nil {
		return runtimeFailure("hostd could not take over from the running generation", err, notifier.Degraded("hostd handover failed"))
	}
	if handover != nil {
		// A failure before commit closes this connection and leaves the old generation serving.
		defer handover.Close()
	}
	host, err := newHost(ctx, buildinfo.Version, os.Getenv)
	if err != nil {
		return runtimeFailure("hostd initialization failed", err, notifier.Degraded("hostd initialization failed"))
	}
	if err := host.StartHostd(ctx); err != nil {
		return runtimeFailure("hostd startup failed", err, notifier.Degraded("hostd startup failed"))
	}
	if err := listeners.bindRuntime(host); err != nil {
		return err
	}
	private := HostdPrivateSocket(socket)
	template := workerStartRequest{Executable: executable, Version: buildinfo.Version, APIMin: 1, APIMax: 1, WorkerID: "runtime-" + strings.ReplaceAll(buildinfo.Version, " ", "-"), UID: os.Geteuid(), GID: os.Getegid(), HostdEndpoint: private, Capability: token, MutationsDisabled: true, Listener: listeners.runtime}
	owned := newOwnedWorkers(ctx, template, startWorker)

	var stopServer context.CancelFunc
	var serverDone chan error
	handedOff := false
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		if ctx.Err() != nil && !handedOff {
			// The goodbye file is shared with the generation that took over: a retiring one never writes it.
			_ = hostdproto.WriteGoodbye(goodbyePath)
		}
		workerErr := owned.shutdown(shutdownCtx)
		var serverErr error
		if stopServer != nil {
			stopServer()
			select {
			case serverErr = <-serverDone:
			case <-shutdownCtx.Done():
				serverErr = runtimeContextFailure(shutdownCtx)
			}
		}
		resultErr = withCleanup("hostd failed or its cleanup did not finish", resultErr, workerErr, serverErr, notifier.Stopping(), host.ShutdownHostd(shutdownCtx))
	}()

	procdiag.EnableSampling()
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: private, StatePath: filepath.Join(stateDir, "fence.json"), UID: os.Geteuid(), GID: os.Getegid(), Token: token, APIMin: 1, APIMax: 1, Workloads: host.WorkloadStatus, OpenSSH: host.OpenSSHStreams, UpdateGate: host.UpdateGate(), WorkerControl: owned, RequestTimeout: 31 * time.Minute, WorkerDiagnostics: workerDiagnosticsOf(host)})
	if err != nil {
		return err
	}
	if err := listeners.bind(server, handover == nil); err != nil {
		return err
	}
	if owner, ok := host.(hostdBridge); ok {
		owner.BindLifecycle(private+".workloads", token, server.Status, server.AcquireActive)
		if err := owner.StartBridge(ctx); err != nil {
			return err
		}
	}
	// The work socket gets the owner only once its capability is bound: published earlier (it was, at creation), its
	// update gate calls reached the worker with no capability, which the worker refuses.
	if work, ok := host.(HostChildWork); ok && config.Owner != nil {
		config.Owner(work)
	}
	serverCtx, serverCancel := context.WithCancel(ctx)
	stopServer = serverCancel
	serverDone = make(chan error, 1)
	// Closed after the result, so the shutdown wait never blocks on a result the run loop already took.
	go func() {
		defer safego.Report()
		defer close(serverDone)
		serverDone <- server.Serve(serverCtx, listeners.lifecycle)
	}()
	_, err = owned.HandleWorkerControl(ctx, hostdproto.WorkerControlRequest{Operation: "start", WorkerID: template.WorkerID, Executable: executable, Version: template.Version, APIMin: 1, APIMax: 1})
	if err == nil {
		_, err = owned.HandleWorkerControl(ctx, hostdproto.WorkerControlRequest{Operation: "ready", WorkerID: template.WorkerID})
	}
	if err == nil {
		_, err = owned.HandleWorkerControl(ctx, hostdproto.WorkerControlRequest{Operation: "activate", WorkerID: template.WorkerID})
	}
	if err == nil && handover != nil {
		// The new worker already serves the shared runtime listener; the handover socket moves last, so the old
		// generation answers it until now.
		err = listeners.commit(handover)
	}
	if err != nil {
		return err
	}
	if err := notifier.Ready(); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(output, "pb daemon hostd ready"); err != nil {
		return runtimeFailure("hostd readiness could not be written", err)
	}
	if config.Ready != nil {
		config.Ready()
	}
	watchdogInterval := notifier.WatchdogInterval()
	var watchdog <-chan time.Time
	if watchdogInterval > 0 {
		watchdogTicker := time.NewTicker(watchdogInterval)
		defer watchdogTicker.Stop()
		watchdog = watchdogTicker.C
	}
	handedOver := make(chan error, 1)
	handoverConfig := hostdproto.HandoverConfig{UID: os.Geteuid(), Token: handoverSecret, Start: listeners.startFiles(), Commit: listeners.commitFiles()}
	go func() {
		defer safego.Report()
		handedOver <- hostdproto.ServeHandover(serverCtx, listeners.handover, handoverConfig)
	}()
	// retire closes when paperboatd is gone (an update or reinstall restarts it); the next host child then takes over
	// within hostdTakeoverLimit, or this generation stops.
	retire := config.Retire
	var takeover <-chan time.Time
	livenessTicker := time.NewTicker(workerLivenessInterval)
	defer livenessTicker.Stop()
	var liveness workerLiveness
	for {
		select {
		case err := <-handedOver:
			if err == nil {
				// The next generation holds the handover socket now: never unlink it or write the shared goodbye,
				// even when a stop signal arrived at the same moment.
				listeners.stopAccepting()
				handedOff = true
			}
			if ctx.Err() != nil {
				return runtimeFailure("hostd was stopped while it served this machine", errHostdStoppedServing, runtimeShutdownCause(ctx), notifier.Draining())
			}
			if err != nil {
				return runtimeFailure("hostd handover listener stopped", err)
			}
			// Teleport's parent Shutdown once the child signalled readiness (lib/service/signals.go): stop accepting,
			// drain, exit 0. A stop signal to this generation, or paperboatd stopping the one that took over (offline,
			// set-user, reset, uninstall: its handover socket goes away), ends the drain and the worker is killed.
			drainCtx, cancel := context.WithTimeout(ctx, runtimewire.DrainLimit)
			defer cancel()
			go watchSuccessor(drainCtx, hostdproto.HandoverPath(socket), cancel)
			return errors.Join(notifier.Draining(), owned.drain(drainCtx))
		case <-retire:
			retire = nil
			takeover = time.After(hostdTakeoverLimit)
		case <-takeover:
			return runtimeFailure("hostd stopped: no new host child took over after paperboatd restarted", errHostdStoppedServing, notifier.Draining())
		case serverErr := <-serverDone:
			if ctx.Err() != nil && serverErr == nil {
				return runtimeFailure("hostd was stopped while it served this machine", errHostdStoppedServing, runtimeShutdownCause(ctx), notifier.Draining())
			}
			return runtimeFailure("hostd lifecycle listener stopped", serverErr)
		case lost := <-owned.lost:
			// Without its worker the machine is not serving; the host child exits and paperboatd starts it again.
			return errors.Join(lost, notifier.Degraded("runtime worker exited"))
		case <-ctx.Done():
			return runtimeFailure("hostd was stopped while it served this machine", errHostdStoppedServing, runtimeShutdownCause(ctx), notifier.Draining())
		case <-livenessTicker.C:
			// The tick's own timestamp can predate a freeze; the gap check needs the time the checker really ran.
			if liveness.silent(server.Status(), time.Now()) {
				owned.dumpActiveStacks(ctx, os.Stderr)
				// Alive but frozen serves nobody either (test-l2, 2026-11-13: offline 2.5 h).
				return errors.Join(runtimeFailure("the runtime worker stopped sending heartbeats", errWorkerSilent), notifier.Degraded("runtime worker stopped sending heartbeats"))
			}
		case <-watchdog:
			if err := notifier.Watchdog(); err != nil {
				return errors.Join(err, notifier.Degraded("watchdog notification failed"))
			}
		}
	}
}

func runWorker(ctx context.Context, args []string, input io.Reader, output, stderr io.Writer) error {
	return runWorkerWith(ctx, args, input, output, stderr, newWorkerFeature)
}
func runWorkerWith(ctx context.Context, args []string, input io.Reader, output, stderr io.Writer, newFeature workerFeatureFactory) (resultErr error) {
	flags := flag.NewFlagSet("worker", flag.ContinueOnError)
	flags.SetOutput(stderr)
	socket := flags.String("socket", "", "hostd lifecycle socket")
	tokenPath := flags.String("token-file", "", "hostd capability token")
	tokenFD := flags.Int("token-fd", -1, "hostd capability token descriptor")
	workerID := flags.String("worker-id", "", "runtime worker identity")
	version := flags.String("version", buildinfo.Version, "runtime version")
	apiMin := flags.Uint("api-min", 1, "minimum hostd API")
	apiMax := flags.Uint("api-max", 1, "maximum hostd API")
	heartbeat := flags.Duration("heartbeat", 5*time.Second, "hostd heartbeat interval")
	waitActivation := flags.Bool("wait-activation", false, "wait for private supervisor activation")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(*socket) || (*tokenPath == "" && *tokenFD < 0) || (*tokenPath != "" && *tokenFD >= 0) || (*tokenPath != "" && !filepath.IsAbs(*tokenPath)) || *workerID == "" || *version == "" || *apiMin == 0 || *apiMin > 1024 || *apiMax < *apiMin || *apiMax > 1024 || *heartbeat < time.Second || *heartbeat > time.Minute {
		return errors.New("invalid worker invocation")
	}
	// SIGQUIT is hostd's graceful drain after a handover (nginx's QUIT).
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGQUIT)
	defer signal.Stop(quit)
	stopDump := handleStackDumpSignal(os.Stderr)
	defer stopDump()
	var token []byte
	var err error
	if *tokenPath != "" {
		token, err = readWorkerToken(*tokenPath)
	} else {
		token, err = readWorkerTokenFD(*tokenFD)
	}
	if err != nil {
		return err
	}
	client, err := hostdproto.NewClient(*socket, token, 5*time.Second, "")
	if err != nil {
		return err
	}
	candidate, err := hostdproto.NewCandidate(client, *workerID, *version, uint16(*apiMin), uint16(*apiMax))
	if err != nil {
		return err
	}
	ready, err := candidate.Ready(ctx)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(output, "ready %d %d\n", ready.Epoch, ready.APIVersion); err != nil {
		return runtimeFailure("worker readiness could not be written", err)
	}
	if *waitActivation {
		if err := awaitWorkerActivation(ctx, input); err != nil {
			if runtimeCausesOnly(err, context.Canceled) {
				return nil
			}
			return err
		}
	}
	active, err := candidate.Activate(ctx)
	if err != nil {
		return err
	}
	procdiag.EnableSampling()
	feature, err := newFeature(ctx, *socket, token, *workerID, active.Epoch, *version)
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if cleanupErr := feature.Shutdown(shutdownCtx); cleanupErr != nil {
			resultErr = withCleanup("runtime worker failed or its cleanup did not finish", resultErr, cleanupErr)
		}
	}()
	// Activation fences the lease before feature startup. Readiness means the
	// feature is usable and its heartbeat is fresh after that startup completes.
	if err := feature.Health(ctx); err != nil {
		return err
	}
	if err := candidate.Heartbeat(ctx); err != nil {
		return runtimeFailure("hostd worker heartbeat failed", err)
	}
	if _, err := fmt.Fprintf(output, "active %d %d\n", active.Epoch, active.APIVersion); err != nil {
		return runtimeFailure("hostd worker activation output could not be written", err)
	}
	ticker := time.NewTicker(*heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return runtimeShutdownCause(ctx)
		case <-quit:
			// A new hostd generation serves the shared runtime listener now:
			// stop accepting, finish in-flight requests, then shut down.
			drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runtimewire.DrainLimit)
			defer cancel()
			if draining, ok := feature.(interface{ DrainLocal(context.Context) error }); ok {
				return draining.DrainLocal(drainCtx)
			}
			return nil
		case <-ticker.C:
			if err := workerFeatureHealthy(ctx, feature); err != nil {
				return err
			}
			if err := freeze.Retry(ctx, workerFreezeLimit, func() error { return candidate.Heartbeat(ctx) }); err != nil {
				return runtimeFailure("hostd worker heartbeat failed", err)
			}
		}
	}
}

func readWorkerTokenFD(descriptor int) ([]byte, error) {
	if descriptor < 3 || descriptor > 16 {
		return nil, errors.New("invalid worker token descriptor")
	}
	file := os.NewFile(uintptr(descriptor), "worker-token")
	if file == nil {
		return nil, errors.New("invalid worker token descriptor")
	}
	return readRuntimeToken(file)
}

func readWorkerToken(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
		return nil, runtimeFailure("invalid worker token file", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, runtimeFailure("opening the runtime token file failed", err)
	}
	return readRuntimeToken(file)
}

// stackDumpSignal asks a worker for every goroutine's stack (DumpStacks). The worker writes them itself and exits:
// the runtime's own SIGABRT traceback can crash on darwin when the signal lands while a thread is in a libc call
// ("unknown pc", then "panic during panic"), losing the stacks of the very freeze being diagnosed.
const stackDumpSignal = syscall.SIGUSR1

func handleStackDumpSignal(sink io.Writer) (stop func()) {
	dump := make(chan os.Signal, 1)
	signal.Notify(dump, stackDumpSignal)
	done := make(chan struct{})
	go func() {
		select {
		case <-dump:
			_ = pprof.Lookup("goroutine").WriteTo(sink, 2)
			os.Exit(2)
		case <-done:
		}
	}()
	return func() { signal.Stop(dump); close(done) }
}
