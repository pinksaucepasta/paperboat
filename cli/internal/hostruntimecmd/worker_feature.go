//go:build darwin || linux || windows

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/freeze"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
)

type workerFeature interface {
	Health(context.Context) error
	Shutdown(context.Context) error
}
type workerFeatureFactory func(context.Context, string, []byte, string, uint64, string) (workerFeature, error)

// featureHost is the part of the production feature host the worker drives.
type featureHost interface {
	BindOwnerUpdateGate([]byte) error
	DeferControlPlaneBind()
	Start(context.Context) error
	State() hostruntime.State
	Shutdown(context.Context) error
	DrainLocal(context.Context) error
	StopAccepting()
	BindControlPlane(context.Context) error
	ResumeAccepting(context.Context) error
}

var newProductionFeatureHost = func(ctx context.Context, version string, environ func(string) string, sessions session.Service, executions execprocess.Service, dispatch *server.NativeDispatchConfig, reconcileSSH func(context.Context, bool) error, workerEpoch uint64, carrierEvents func(context.Context, bool, bool) error) (featureHost, error) {
	return hostruntime.NewProductionFeatureHost(ctx, version, environ, sessions, executions, dispatch, reconcileSSH, workerEpoch, carrierEvents)
}

type activeFeature struct {
	host   featureHost
	bridge *workloadbridge.Client
}

func (f *activeFeature) Health(ctx context.Context) error     { return f.bridge.Health(ctx) }
func (f *activeFeature) DrainLocal(ctx context.Context) error { return f.host.DrainLocal(ctx) }
func (f *activeFeature) StopAccepting()                       { f.host.StopAccepting() }
func (f *activeFeature) BindControlPlane(ctx context.Context) error {
	return f.host.BindControlPlane(ctx)
}
func (f *activeFeature) ResumeAccepting(ctx context.Context) error {
	return f.host.ResumeAccepting(ctx)
}
func (f *activeFeature) Shutdown(ctx context.Context) error {
	defer f.bridge.Close()
	return f.host.Shutdown(ctx)
}
func newWorkerFeature(ctx context.Context, endpoint string, token []byte, worker string, epoch uint64, version string) (workerFeature, error) {
	bridge, err := workloadbridge.NewClient(endpoint+".workloads", token, worker, epoch, "")
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			bridge.Close()
		}
	}()
	if err = bridge.Health(ctx); err != nil {
		return nil, err
	}
	sessions, err := bridge.Sessions()
	if err != nil {
		return nil, err
	}
	executions, err := bridge.Executions()
	if err != nil {
		return nil, err
	}
	// The worker holds the machine's one connection itself (one-service design): no separate carrier process, no
	// dispatch to one, no carrier generations.
	host, err := newProductionFeatureHost(ctx, version, os.Getenv, sessions, executions, nil, nil, epoch, nil)
	if err != nil {
		return nil, err
	}
	if err = host.BindOwnerUpdateGate(token); err != nil {
		return nil, runtimeFailure("runtime feature startup failed", err, host.Shutdown(ctx))
	}
	if ctx.Value(deferControlPlaneBindKey{}) != nil {
		host.DeferControlPlaneBind()
	}
	if err = host.Start(ctx); err != nil {
		return nil, runtimeFailure("runtime feature startup failed", err, host.Shutdown(ctx))
	}
	if host.State() != hostruntime.Running {
		return nil, runtimeFailure("runtime feature did not become ready", hostruntime.ErrHostInvalid, host.Shutdown(ctx))
	}
	success = true
	return &activeFeature{host: host, bridge: bridge}, nil
}

// workerHealthRetry is the pause before the one retry of a failed feature health check. A single failed call (a
// reset connection to the session owner) ended the worker and hostd with it, cutting every carrier for the 5 s
// systemd restart; an owner that is really gone fails the retry too and ends the worker within a second.
var workerHealthRetry = 250 * time.Millisecond

// workerFreezeLimit: a feature health or hostd heartbeat call that fails after the process was frozen for longer
// than this failed on the freeze, not on its peer, and is tried once more (internal/freeze).
const workerFreezeLimit = 5 * time.Second

func workerFeatureHealthy(ctx context.Context, feature workerFeature) error {
	return freeze.Retry(ctx, workerFreezeLimit, func() error { return workerFeatureHealthyOnce(ctx, feature) })
}

func workerFeatureHealthyOnce(ctx context.Context, feature workerFeature) error {
	err := feature.Health(ctx)
	if err == nil || ctx.Err() != nil || errors.Is(err, workloadbridge.ErrFenced) { // fenced: end at once
		return err
	}
	select {
	case <-ctx.Done():
		return err
	case <-time.After(workerHealthRetry):
	}
	return feature.Health(ctx)
}
