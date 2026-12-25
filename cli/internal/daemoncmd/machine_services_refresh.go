package daemoncmd

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The announced-service list is fetched when the server's machine_services topic says a snapshot
// changed (a port opened or closed), on a local nudge, and otherwise rarely. The server's snapshot
// lease (machineservices.LeaseFor: longer than a host's gap between reports) is not renewed from here: a host renews it by announcing, a content-identical
// renewal moves no topic, and a host that goes away leaves the inventory, which withdraws its
// ports. Renewing before the earliest lease of every machine in the account cost one GET every
// ~7 s per idle daemon (F21-19).
const (
	// machineServicesIdleRefresh is the net under the topic (machineevents.DefaultFallbackInterval says why it is this long).
	machineServicesIdleRefresh  = machineevents.DefaultFallbackInterval
	machineServicesTimeout      = 10 * time.Second
	machineServicesFirstRetry   = 2 * time.Second
	machineServicesMaximumRetry = 30 * time.Second
	// machineServicesSpacing folds a burst of topic moves (a machine that starts announces its ports one after the
	// other): the first is read at once, the rest together.
	machineServicesSpacing = time.Second
	// The machine-name service restarts with every update: until guardRestartGrace has passed that is no failure
	// to show, and the retry stays short. Prior art: tailscale health.Warnable TimeToVisible.
	guardRestartGrace = time.Minute
	guardRestartRetry = 3 * time.Second
)

type serviceApplier interface {
	ApplyServices(context.Context, []api.MachineServicesMachine) error
}

type machineServicesFetch func(context.Context) ([]api.MachineServicesMachine, error)

func machineServicesFetcher(serverURL string, auth *sessionauth.Source, transport http.RoundTripper) machineServicesFetch {
	return func(ctx context.Context) ([]api.MachineServicesMachine, error) {
		credential, err := auth.WithContext(ctx).Credential()
		if err != nil {
			return nil, err
		}
		return api.New(serverURL, credential, &http.Client{Transport: transport}).MachineServices(ctx)
	}
}

// refreshMachineServices reports into steps: a failing fetch or apply is the machine_services step, retried
// with doubling jittered waits (backoff.Retry) and shown by pb doctor until it succeeds. It reads nothing at start: the
// first inventory reads the services itself, and before it there is no machine to apply them to.
func refreshMachineServices(ctx context.Context, steps *health.Registry, coordinator serviceApplier, fetch machineServicesFetch, changed, nudge <-chan struct{}) {
	defer safego.Report()
	timer := time.NewTimer(machineServicesIdleRefresh)
	defer timer.Stop()
	var read time.Time // when the last read began
	failures := 0
	var guardDownSince time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-nudge:
			stopTimer(timer)
		case <-changed:
			stopTimer(timer)
			if wait := machineServicesSpacing - time.Since(read); wait > 0 {
				timer.Reset(wait)
				continue
			}
		}
		read = time.Now()
		stepCtx, cancel := context.WithTimeout(ctx, machineServicesTimeout)
		services, err := fetch(stepCtx)
		reason := err
		if err == nil {
			err = coordinator.ApplyServices(stepCtx, services)
			if err != nil {
				// pb doctor shows the reason's text: the local access step and cause, not "operation failed".
				reason = errors.New("applying them to local machine access: " + localdaemon.LocalAccessCause(err))
			}
		}
		cancel()
		wait := machineServicesIdleRefresh
		if err == nil {
			failures, guardDownSince = 0, time.Time{}
			steps.Set(localdaemon.StepMachineServices, health.Ready, "", 0)
		} else if ctx.Err() == nil {
			failures++
			wait = backoff.Retry(failures, machineServicesFirstRetry, machineServicesMaximumRetry)
			if !guardUnreachable(err) {
				guardDownSince = time.Time{}
			} else if guardDownSince.IsZero() {
				guardDownSince = time.Now()
			}
			if !guardDownSince.IsZero() && time.Since(guardDownSince) < guardRestartGrace {
				wait = min(wait, guardRestartRetry)
			} else {
				steps.Fail(localdaemon.StepMachineServices, reason, wait)
			}
			diagnosticlog.TryWarn("could not refresh the announced services; the next attempt follows", "error", err)
		}
		timer.Reset(wait)
	}
}

// guardUnreachable is an apply that could not reach the machine-name service at all.
func guardUnreachable(err error) bool {
	var step interface{ LocalAccessStep() string }
	return errors.As(err, &step) && step.LocalAccessStep() == "guard_connect"
}

func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}
