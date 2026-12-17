//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"golang.org/x/sys/windows"
)

// RunHostChildHostd is hostd inside pb daemon __host on Windows, as on Unix (worker_unix.go): it owns the workloads,
// serves its private pipe (named for the login user, admitting only that SID) and starts the worker as a same-user
// child that gets the in-memory capability token on its control pipe. It returns when ctx ends or a part fails; the
// host child then exits and paperboatd starts it again.
func RunHostChildHostd(ctx context.Context, output io.Writer, config HostChildHostd) error {
	return runHostdWith(ctx, output, config,
		func(ctx context.Context, version string, environ func(string) string) (hostdHost, error) {
			return hostruntime.NewProductionOwner(ctx, version, environ)
		},
		func(ctx context.Context, r workerStartRequest) (workerProcess, error) {
			sid, err := currentWindowsSID()
			if err != nil {
				return nil, err
			}
			return startWindowsRuntimeWorkerForRelease(ctx, r.Executable, r.HostdEndpoint, r.Capability, r.Listener, sid, r.WorkerID, r.Version, r.APIMin, r.APIMax)
		},
	)
}

func runHostdWith(ctx context.Context, output io.Writer, config HostChildHostd, newHost hostdHostFactory, startWorker hostdWorkerFactory) (resultErr error) {
	socket, stateDir, executable, token := config.Socket, config.StateDir, config.Executable, config.Token
	if !validWindowsPipe(socket) || !filepath.IsAbs(stateDir) || filepath.Clean(stateDir) != stateDir || !filepath.IsAbs(executable) || filepath.Clean(executable) != executable || len(token) != 32 {
		return errors.New("hostd requires its pipe, state and executable paths and a capability token")
	}
	if err := validateWindowsWorkerExecutable(executable); err != nil {
		return err
	}
	sid, err := currentWindowsSID()
	if err != nil {
		return err
	}
	if err := ensureWindowsHostdStateDirectory(stateDir, sid); err != nil {
		return err
	}
	// A stop signal (OS shutdown, uninstall, a service stop) is a goodbye: the worker's final observation says so.
	// The marker is cleared here so a crash never leaves the next start saying goodbye.
	goodbyePath := filepath.Join(stateDir, hostdproto.GoodbyeFile)
	if err := errors.Join(hostdproto.ClearGoodbye(goodbyePath), os.Setenv(hostruntime.GoodbyeFileEnv, goodbyePath)); err != nil {
		return err
	}
	if err := pinWindowsHostdShell(); err != nil {
		return err
	}
	host, err := newHost(ctx, buildinfo.Version, os.Getenv)
	if err != nil {
		return runtimeFailure("hostd initialization failed", err)
	}
	if err := host.StartHostd(ctx); err != nil {
		return err
	}
	// The generation this one replaces (after paperboatd restarted for an update or reinstall) shares the runtime
	// listener and keeps accepting on it until this generation's worker is ready to (hostdproto handover_windows.go):
	// the socket never closes. Without one, bind fresh. As on Unix, hostd holds the listener and every worker gets it.
	// Ported from 5de27f71b6 worker_windows.go.
	var handover *hostdproto.Handover
	var shared []byte
	if previous, secret, readErr := readWindowsHandover(stateDir); readErr == nil {
		handover, shared, err = hostdproto.DialHandover(ctx, previous, secret)
		if errors.Is(err, hostdproto.ErrNoHandover) {
			handover, err = nil, nil
		}
		if err != nil {
			return runtimeFailure("hostd could not take over from the running generation", err)
		}
		if handover != nil {
			// Closing before the commit leaves the old generation serving.
			defer handover.Close()
		}
	}
	runtimeListener, err := windowsRuntimeListener(host, shared)
	if err != nil {
		return err
	}
	if runtimeListener != nil {
		defer runtimeListener.Close()
	}

	template := workerStartRequest{Executable: executable, Version: buildinfo.Version, APIMin: 1, APIMax: 1, WorkerID: "runtime-" + strings.ReplaceAll(buildinfo.Version, " ", "-"), HostdEndpoint: socket, Capability: token, MutationsDisabled: true, Listener: runtimeListener}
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
		resultErr = withCleanup("hostd failed or its cleanup did not finish", resultErr, workerErr, serverErr, host.ShutdownHostd(shutdownCtx))
	}()

	procdiag.EnableSampling()
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: socket, StatePath: filepath.Join(stateDir, "fence.json"), SID: sid, Token: token, APIMin: 1, APIMax: 1, Workloads: host.WorkloadStatus, OpenSSH: host.OpenSSHStreams, UpdateGate: host.UpdateGate(), WorkerControl: owned, RequestTimeout: 31 * time.Minute, WorkerDiagnostics: workerDiagnosticsOf(host)})
	if err != nil {
		return err
	}
	if owner, ok := host.(hostdBridge); ok {
		owner.BindLifecycle(socket+".workloads", token, server.Status, server.AcquireActive)
		if err := owner.StartBridge(ctx); err != nil {
			return err
		}
	}
	if work, ok := host.(HostChildWork); ok && config.Owner != nil { // once its capability is bound (worker_unix.go says why)
		config.Owner(work)
	}
	serverCtx, serverCancel := context.WithCancel(ctx)
	stopServer = serverCancel
	serverDone = make(chan error, 1)
	go func() { defer safego.Report(); defer close(serverDone); serverDone <- server.Run(serverCtx) }()
	if err := waitForWindowsHostdPipe(ctx, socket, sid, token, serverDone); err != nil {
		return err
	}
	_, err = owned.HandleWorkerControl(ctx, hostdproto.WorkerControlRequest{Operation: "start", WorkerID: template.WorkerID, Executable: executable, Version: template.Version, APIMin: 1, APIMax: 1})
	if err == nil {
		_, err = owned.HandleWorkerControl(ctx, hostdproto.WorkerControlRequest{Operation: "ready", WorkerID: template.WorkerID})
	}
	if err == nil {
		_, err = owned.HandleWorkerControl(ctx, hostdproto.WorkerControlRequest{Operation: "activate", WorkerID: template.WorkerID})
	}
	// The worker starts every component before the previous generation stops accepting; only its accepting comes
	// after it, so connections wait in the socket's queue for milliseconds.
	if err == nil && handover != nil {
		err = handover.Commit(func() error { return owned.bindControlPlane(ctx) })
	} else if err == nil {
		err = owned.bindControlPlane(ctx)
	}
	if err != nil {
		return err
	}
	handoverPipe := hostdproto.HandoverPath(socket)
	handoverListener, err := server.Listen(handoverPipe)
	if err != nil {
		return err
	}
	defer handoverListener.Close()
	handoverSecret, err := writeWindowsHandover(stateDir, handoverPipe)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(output, "pb daemon hostd ready"); err != nil {
		return runtimeFailure("hostd readiness could not be written", err)
	}
	if config.Ready != nil {
		config.Ready()
	}
	handedOver := make(chan error, 1)
	go func() {
		defer safego.Report()
		handedOver <- hostdproto.ServeHandover(serverCtx, hostdproto.HandoverConfig{Token: handoverSecret, Listener: func() net.Listener { return handoverListener }, Share: func(pid uint32) ([]byte, error) {
			if runtimeListener == nil {
				return nil, errors.New("hostd has no runtime listener to share")
			}
			return hostdproto.ShareSocket(runtimeListener, pid)
		}, StopAccepting: owned.stopAccepting, Resume: owned.resumeAccepting})
	}()
	// retire closes when paperboatd said "retire" and exited; the next host child then takes over within
	// hostdTakeoverLimit, or this generation stops.
	retire := config.Retire
	var takeover <-chan time.Time
	livenessTicker := time.NewTicker(workerLivenessInterval)
	defer livenessTicker.Stop()
	var liveness workerLiveness
	for {
		select {
		case err := <-handedOver:
			if err == nil {
				// The next generation serves the worker address and records its own handover pipe.
				_ = handoverListener.Close()
				handedOff = true
			}
			if ctx.Err() != nil {
				return runtimeShutdownCause(ctx)
			}
			if err != nil {
				return runtimeFailure("hostd handover listener stopped", err)
			}
			// This generation finishes its accepted work (its SSH bridges included), bounded like Unix, and exits. A
			// stop signal, or paperboatd stopping the generation that took over, ends the drain.
			drainCtx, cancel := context.WithTimeout(ctx, runtimewire.DrainLimit)
			defer cancel()
			go watchWindowsSuccessor(drainCtx, stateDir, handoverPipe, cancel)
			return owned.drain(drainCtx)
		case <-retire:
			retire = nil
			takeover = time.After(hostdTakeoverLimit)
		case <-takeover:
			return runtimeFailure("hostd stopped: no new host child took over after paperboatd restarted", errHostdStoppedServing)
		case <-ctx.Done():
			return runtimeShutdownCause(ctx)
		case serverErr := <-serverDone:
			if ctx.Err() != nil && serverErr == nil {
				return runtimeShutdownCause(ctx)
			}
			return runtimeFailure("hostd lifecycle listener stopped", serverErr)
		case lost := <-owned.lost:
			// Without its worker the machine is not serving; the host child exits and paperboatd starts it again.
			return lost
		case <-livenessTicker.C:
			// The tick's own timestamp can predate a freeze; the gap check needs the time the checker really ran.
			if liveness.silent(server.Status(), time.Now()) {
				owned.dumpActiveStacks(ctx, os.Stderr)
				return runtimeFailure("the runtime worker stopped sending heartbeats", errWorkerSilent)
			}
		}
	}
}

// pinWindowsHostdShell: the host child's environment (paperboatd's, service.UserChildEnvironment) need not carry
// ComSpec and never carries a PAPERBOAT_SHELL from the user's profile, so pin the native shell the host validates.
func pinWindowsHostdShell() error {
	if os.Getenv("PAPERBOAT_SHELL") != "" {
		return nil
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	return os.Setenv("PAPERBOAT_SHELL", filepath.Join(system, "cmd.exe"))
}
