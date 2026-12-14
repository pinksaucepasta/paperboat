//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
)

// servingCarrier is what a carrier runs while it holds the serving role.
type servingCarrier struct {
	peer          *productionNativePeerService
	authorization Service
	usage         *hostBandwidthService
	unlock        func() error
}

// roleLockWait bounds how long a carrier that is meant to serve waits for the previous one to leave.
const roleLockWait = 30 * time.Second

// ErrCarrierRoleBusy means another carrier still serves the machine's network.
var ErrCarrierRoleBusy = errors.New("another carrier still serves this machine; it releases the network at the end of an update")

// carrierRenewalTopics wake the carrier's signed-network renewal: machine_access (grant, access session and
// CLI-session revocation) and peer_network (a peer paired, re-keyed or revoked, a relay changed). A renewal that reports
// unchanged endpoints moves neither (migration 186 publishes only a changed set; 202 never publishes the generation
// bump), so the 46aa1e11 loop cannot recur. Without a change the carrier renews on the engine's idle cadence (F21-18).
var carrierRenewalTopics = []machineevents.Topic{machineevents.TopicMachineAccess, machineevents.TopicPeerNetwork}

// hostRenewalTopics wake the host engine's signed-network renewal: peer_network alone, which a machine entering or
// leaving the mesh moves too (migration 373). Inventory (renames, capabilities, leases anywhere in the account) once
// woke every endpoint of an 89-machine account about every 36 s (FIX-PERF-SERVER, 2026-11-16).
var hostRenewalTopics = []machineevents.Topic{machineevents.TopicPeerNetwork}

func (c *ProductionCarrier) Start(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrProductionInvalid
	}
	c.runCtx = ctx
	if c.standby {
		return nil
	}
	wait, cancel := context.WithTimeout(ctx, roleLockWait)
	defer cancel()
	return c.serve(wait)
}

func (c *ProductionCarrier) Shutdown(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrProductionInvalid
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	serving := c.serving
	c.serving = nil
	if serving == nil {
		return nil
	}
	return serving.stop(ctx)
}

// ProductionCarrier owns one native connection carrier generation of the
// account. It neither boots a feature worker nor owns terminal, exec, or
// transfer state.
type ProductionCarrier struct {
	events *machineevents.Hub
	// assemble opens the state files and builds the serving parts; it runs
	// only under the role lock, so one carrier at a time owns that state.
	assemble func() (*servingCarrier, error)
	// roleLock is the file lock of the serving role (empty on Windows: one carrier).
	roleLock string
	// standby is an update's candidate: it prepares nothing that touches state
	// or the network until StartNetwork, after the serving carrier released the role.
	standby bool
	mu      sync.Mutex
	runCtx  context.Context
	serving *servingCarrier
}

// awaitRoleLock takes the serving role's lock, waiting until ctx ends for the previous holder to leave. Any other
// failure returns at once: a refused lock file used to be retried silently until the deadline (W21, a Windows test VM).
func awaitRoleLock(ctx context.Context, path string) (func() error, error) {
	for {
		unlock, err := lockCarrierFile(path)
		if err == nil {
			return unlock, nil
		}
		if !carrierLockBusy(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ErrCarrierRoleBusy, ctx.Err(), err)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// serve takes the role, assembles the serving parts and starts them.
func (c *ProductionCarrier) serve(wait context.Context) (err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serving != nil {
		return nil
	}
	unlock := func() error { return nil }
	if c.roleLock != "" {
		if unlock, err = awaitRoleLock(wait, c.roleLock); err != nil {
			return err
		}
	}
	serving, err := c.assemble()
	if err != nil {
		return errors.Join(err, unlock())
	}
	serving.unlock = unlock
	if err := serving.start(c.runCtx); err != nil {
		return errors.Join(err, serving.stop(context.WithoutCancel(c.runCtx)))
	}
	c.serving = serving
	diagnosticlog.TryInfo("carrier generation", "stage", "network_started")
	return nil
}

// stop closes the network and the services before the role is released, so the next holder owns quiet state.
func (s *servingCarrier) stop(ctx context.Context) error {
	// Close listeners and bridges before their identity refresh and usage owner.
	diagnosticlog.TryInfo("carrier shutdown", "stage", "start")
	peerErr := s.peer.Shutdown(ctx)
	diagnosticlog.TryInfo("carrier shutdown", "stage", "peer_complete", "failed", peerErr != nil)
	authErr := s.authorization.Shutdown(ctx)
	diagnosticlog.TryInfo("carrier shutdown", "stage", "authorization_complete", "failed", authErr != nil)
	// The next holder resumes the checkpoint; waiting for the control plane to take the bytes would hold the role.
	usageErr := s.usage.checkpoint(ctx)
	diagnosticlog.TryInfo("carrier shutdown", "stage", "usage_checkpoint_complete", "failed", usageErr != nil)
	result := errors.Join(peerErr, authErr, usageErr, s.unlock())
	diagnosticlog.TryInfo("carrier shutdown", "stage", "complete", "failed", result != nil)
	return result
}

func (s *servingCarrier) start(ctx context.Context) error {
	if err := s.authorization.Start(ctx); err != nil {
		return err
	}
	return s.peer.Start(ctx)
}
