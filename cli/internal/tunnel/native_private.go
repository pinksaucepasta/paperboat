package tunnel

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/clientauthority"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

// DialPrivateSession shares the daemon's root-verified native runtime. Callers
// must obtain their exact resource grant before calling this network operation;
// generation is the machine installation that grant names, so the dial lists
// nothing (it listed every machine of the account per connection).
func (t *PeerTerminalTunnel) DialPrivateSession(ctx context.Context, machineID string, generation uint64) (tunnellease.NativePrivateSession, error) {
	// Machine access carries authorized raw TCP streams. The tunnel class
	// negotiates HTTP/3 and is dispatched to a different host handler.
	return t.dialPrivate(ctx, machineID, generation, peerquic.ClassInteractive, false)
}

// DialPrivateKnown is DialPrivateSession without a grant just issued: a machine of the signed network this computer
// already has is dialed without asking Paperboat, which may be away.
func (t *PeerTerminalTunnel) DialPrivateKnown(ctx context.Context, machineID string, generation uint64) (tunnellease.NativePrivateSession, error) {
	return t.dialPrivate(ctx, machineID, generation, peerquic.ClassInteractive, true)
}

// DialPrivatePackets is DialPrivateSession for UDP ports: their packets have an association of their own, so a flood of
// them never holds up a terminal's.
func (t *PeerTerminalTunnel) DialPrivatePackets(ctx context.Context, machineID string, generation uint64) (tunnellease.NativePrivateSession, error) {
	return t.dialPrivate(ctx, machineID, generation, peerquic.ClassDatagram, false)
}

func (t *PeerTerminalTunnel) dialPrivate(ctx context.Context, machineID string, generation uint64, class peerquic.Class, known bool) (tunnellease.NativePrivateSession, error) {
	if t == nil || ctx == nil || machineID == "" || generation == 0 {
		return nil, ErrPeerTerminalInvalid
	}
	credential, err := dialCredential(ctx, t.config.Auth, known, &t.offlineAsk)
	if err != nil {
		return nil, err
	}
	profile, err := t.config.Store.Load(t.config.Issuer)
	if err != nil {
		return nil, err
	}
	client := api.New(t.config.Issuer, credential, t.config.HTTPClient)

	// Native network bindings authenticate the remote peer, including a teammate's machine that
	// is shared into a team. Its endpoint certificate is private to the owner's account, so
	// loading it here would reject exactly the shared machines this path exists for.
	identity, err := t.authorities.ResolveLocal(ctx, clientauthority.Request{Store: t.config.Store, Client: client, Issuer: t.config.Issuer, AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID, Now: t.config.Now().UTC()})
	if err != nil {
		return nil, err
	}
	var admitted func(*tailnet.Authority) bool // nil: a refresh fetches the scope of the new grant
	if known {
		admitted = func(network *tailnet.Authority) bool { _, err := network.Descriptor(machineID); return err == nil }
	}
	runtime, consumed, err := t.acquireNativeRuntime(ctx, profile.Account.ID, profile.CLIClientSessionID, identity, admitted)
	if !consumed {
		identity.Clear()
	}
	if err != nil {
		return nil, err
	}
	session, err := runtime.Dial(ctx, machineID, class)
	return session, reachFailure(err)
}

// reachError names, as data, why a machine could not be dialed (errorreport.MachineReach reads it).
type reachError struct {
	cause errorreport.ReachCause
	err   error
}

func (e *reachError) Error() string           { return e.err.Error() }
func (e *reachError) Unwrap() error           { return e.err }
func (e *reachError) DiagnosticReach() string { return string(e.cause) }

func reachFailure(err error) error {
	var notReady *native.PathNotReadyError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tailnet.ErrAdmission) || errors.Is(err, tailnet.ErrAuthority):
		return &reachError{errorreport.ReachNotInNetwork, err}
	case errors.As(err, &notReady) || errors.Is(err, mesh.ErrPeerUnreachable):
		return &reachError{errorreport.ReachNoPath, err}
	}
	return err
}
