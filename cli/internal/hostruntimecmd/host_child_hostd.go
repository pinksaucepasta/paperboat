package hostruntimecmd

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// HostChildHostd is hostd inside pb daemon __host: its private lifecycle socket and state under the login user's
// runtime directory, the executable the worker runs, and the capability token the host child made in memory for
// this run (no token file: the worker gets it on an inherited descriptor or handle).
type HostChildHostd struct {
	Socket, StateDir, Executable string
	Token                        []byte
	// Owner, when set, gets hostd's workload owner once it exists: the host child's work socket asks it for the
	// worker's open SSH connections and file transfers (GET /v1/local/busy).
	Owner func(HostChildWork)
	// Ready, when set, is called once hostd serves ("pb daemon hostd ready"): its components started (peer transport,
	// managed SSH with the host keys published) and the worker is active. The host child's "ready" waits for it.
	Ready func()
	// Retire, closed when paperboatd is gone, makes hostd wait for the next host child to take its listeners over
	// (bounded) instead of stopping.
	Retire <-chan struct{}
}

// HostChildWork is what the worker is serving now.
type HostChildWork interface {
	OpenSSHStreams(context.Context) (int, error)
	FileTransfers(context.Context) (int, error)
	// HandleUpdateGate is the worker's update gate (target, candidate probe, transfer drain, rollback).
	HandleUpdateGate(context.Context, hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error)
}

// hostdTakeoverLimit bounds how long a retired generation serves on, waiting for the restarted paperboatd's host child
// to take over (a variable for tests).
var hostdTakeoverLimit = 2 * time.Minute

// successorPoll is how often a draining generation checks that the one that took over still serves.
var successorPoll = 2 * time.Second
