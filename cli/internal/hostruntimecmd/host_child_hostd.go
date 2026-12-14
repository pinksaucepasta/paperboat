package hostruntimecmd

import (
	"context"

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
}

// HostChildWork is what the worker is serving now.
type HostChildWork interface {
	OpenSSHStreams(context.Context) (int, error)
	FileTransfers(context.Context) (int, error)
	// HandleUpdateGate is the worker's update gate (target, candidate probe, transfer drain, rollback).
	HandleUpdateGate(context.Context, hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error)
}
