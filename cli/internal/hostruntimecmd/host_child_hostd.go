package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// setTakeover tells the worker this hostd starts whether it continues a running one; an inherited value never does.
func setTakeover(takeover bool) error {
	if !takeover {
		return os.Unsetenv(hostruntime.TakeoverEnv)
	}
	return os.Setenv(hostruntime.TakeoverEnv, "1")
}

// HostChildHostd is hostd inside pb daemon __host: its private lifecycle socket and state under the login user's
// runtime directory, the executable the worker runs, and the capability token the host child made in memory for
// this run (no token file: the worker gets it on an inherited descriptor or handle).
type HostChildHostd struct {
	Socket, StateDir, Executable string
	Token                        []byte
	// Owner, when set, gets hostd's workload owner once it exists: the host child's work socket asks it for the
	// worker's open SSH connections and file transfers (GET /v1/local/busy).
	Owner func(HostChildWork)
	// Ready, when set, is called once hostd serves ("pb daemon hostd ready"): its local components started (peer
	// transport among them), the worker active and a handover committed. Components that ask the control plane
	// (hostd.Component.Remote) may still be starting. The host child's "ready" waits for it.
	Ready func()
	// Retire, closed when paperboatd is gone, makes hostd wait for the next host child to take its listeners over
	// (bounded) instead of stopping.
	Retire <-chan struct{}
}

// HostChildWork is what the worker is serving now.
type HostChildWork interface {
	OpenSSHStreams(context.Context) (int, error)
	FileTransfers(context.Context) (int, error)
	// Whois names the visitor of an open private connection to an app on this machine.
	Whois(context.Context, string, netip.AddrPort) (appidentity.Visitor, error)
	// HandleUpdateGate is the worker's update gate (target, candidate probe, transfer drain, rollback).
	HandleUpdateGate(context.Context, hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error)
}

// hostdTakeoverLimit bounds how long a retired generation serves on, waiting for the restarted paperboatd's host child
// to take over (a variable for tests).
var hostdTakeoverLimit = 2 * time.Minute

// successorPoll is how often a draining generation checks that the one that took over still serves.
var successorPoll = 2 * time.Second

// announceHostdReady is the last step of hostd's start on every platform, once the worker is active and a handover
// committed: the "pb daemon hostd ready" line, then the host child's Ready hook (its "ready", which pb daemon restart
// waits for).
func announceHostdReady(output io.Writer, ready func()) error {
	if _, err := fmt.Fprintln(output, "pb daemon hostd ready"); err != nil {
		return runtimeFailure("hostd readiness could not be written", err)
	}
	if ready != nil {
		ready()
	}
	return nil
}
