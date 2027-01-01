package app

import (
	"context"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/health"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"

	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
)

type tunnelLeaseReconciler interface {
	Reconcile(context.Context, string, string, string) (tunnelstore.ReconcileTunnelLeasesV1Result, error)
}

func certificateTelemetry(producer *telemetry.Producer) func(context.Context, tunnelv1.CertificateTelemetryEvent) {
	return func(_ context.Context, event tunnelv1.CertificateTelemetryEvent) {
		if producer == nil {
			return
		}
		operation := telemetry.CertificateIssue
		switch event.Operation {
		case "renew":
			operation = telemetry.CertificateRenew
		case "replace":
			operation = telemetry.CertificateReplace
		case "revoke":
			operation = telemetry.CertificateRevoke
		}
		outcome, retry := telemetry.CertificateSucceeded, health.RetryNone
		if event.Outcome != "success" {
			outcome, retry = telemetry.CertificateFailed, health.RetryScheduled
		}
		_ = producer.RecordCertificateLifecycle(telemetry.CertificateLifecycleInput{
			Operation: operation, Outcome: outcome, Retry: retry, NextRetryAt: event.NextRetryAt,
			Identity: telemetry.ProducerIdentity{IDs: sharedtelemetry.SafeIDs{DomainID: event.DomainID, CertificateID: event.CertificateID}},
		})
	}
}

type tunnelExpiryReconciler interface {
	ReconcileExpired(context.Context, tunnelv1.ExpiryReconcileRequest) ([]tunnelv1.MutationResult, error)
	SettleAddressMoves(context.Context, tunnelv1.ExpiryReconcileRequest) error
	FollowServices(ctx context.Context, actorID string) error
}

func tunnelLeaseReconciliationWorker(service tunnelLeaseReconciler, interval time.Duration, producers ...*telemetry.Producer) workers.Worker {
	return periodicTunnelWorker(interval, func(ctx context.Context) error {
		requestID, correlationID, err := tunnelWorkerRequestIDs()
		if err != nil {
			return fmt.Errorf("allocate tunnel lease reconciliation identity: %w", err)
		}
		_, err = service.Reconcile(ctx, "paperboat-server.tunnel-lease-reconciler", correlationID, requestID)
		if err != nil {
			recordLeaseCleanup(producers, telemetry.LeaseCleanupFailed, requestID, correlationID, health.RetryScheduled, time.Now().UTC().Add(interval))
			return fmt.Errorf("reconcile tunnel leases: %w", err)
		}
		recordLeaseCleanup(producers, telemetry.LeaseCleanupSucceeded, requestID, correlationID, health.RetryNone, time.Time{})
		return nil
	})
}

func recordLeaseCleanup(producers []*telemetry.Producer, outcome telemetry.LeaseCleanupOutcome, requestID, correlationID string, retry health.RetryDecision, nextRetryAt time.Time) {
	if len(producers) == 0 || producers[0] == nil {
		return
	}
	_ = producers[0].RecordLeaseCleanup(telemetry.LeaseCleanupInput{
		Outcome: outcome, Retry: retry, NextRetryAt: nextRetryAt,
		Identity: telemetry.ProducerIdentity{RequestID: requestID, CorrelationID: correlationID},
	})
}

func tunnelExpiryReconciliationWorker(service tunnelExpiryReconciler, interval time.Duration) workers.Worker {
	return periodicTunnelWorker(interval, func(ctx context.Context) error {
		requestID, correlationID, err := tunnelWorkerRequestIDs()
		if err != nil {
			return fmt.Errorf("allocate tunnel expiry reconciliation identity: %w", err)
		}
		_, err = service.ReconcileExpired(ctx, tunnelv1.ExpiryReconcileRequest{
			Limit: 100, ActorID: "paperboat-server.tunnel-expiry-reconciler", ActorType: "system",
			RequestID: requestID, CorrelationID: correlationID,
		})
		if err != nil {
			return fmt.Errorf("reconcile tunnel expiry: %w", err)
		}
		// The same sweep finishes the address changes whose new name every edge now serves.
		if err := service.SettleAddressMoves(ctx, tunnelv1.ExpiryReconcileRequest{
			Limit: 100, ActorID: "paperboat-server.tunnel-address-settler", ActorType: "system",
			RequestID: requestID, CorrelationID: correlationID,
		}); err != nil {
			return fmt.Errorf("settle tunnel address moves: %w", err)
		}
		// And the tunnels of a device that got another address go on at the new one.
		if err := service.FollowServices(ctx, "paperboat-server.tunnel-service-follower"); err != nil {
			return fmt.Errorf("follow the services of tunnels: %w", err)
		}
		return nil
	})
}

func tunnelWorkerRequestIDs() (string, string, error) {
	request, err := uuid.NewRandom()
	if err != nil {
		return "", "", err
	}
	correlation, err := uuid.NewRandom()
	if err != nil {
		return "", "", err
	}
	return "request_" + request.String(), "correlation_" + correlation.String(), nil
}

// periodicTunnelWorker runs one iteration every interval. A failed iteration is recorded (worker
// progress and support signals), then retried after a jittered exponential backoff; only cancellation ends
// the worker. Returning the error instead made the supervisor stop every worker and the server exit on one
// database blip (S1). Prior art: Teleport runs background loops as retrying services
// (lib/utils/retryutils Linear with jitter) and Headscale's batcher logs and continues; neither exits on a
// loop error.
func periodicTunnelWorker(interval time.Duration, run func(context.Context) error) workers.Worker {
	if interval <= 0 {
		interval = time.Second
	}
	return pausedWorker(interval, interval, run)
}

// teamConfigSyncInterval is how soon a change of a team's policy reaches the machines whose config sync it starts or stops.
const teamConfigSyncInterval = 15 * time.Second

// listenerWorker runs LISTEN sessions of at most session back to back. Pausing between them (periodicTunnelWorker
// waited 25 s after every 24 s session) left the listener detached about half the time: a NOTIFY in that half woke no
// waiting host, which then learned of a grant or revocation only at its 5 s recheck (Linux test VM 2026-11-09: 5 of 12 team
// share changes reached the host 0.9-4.0 s late). A failed session still backs off.
func listenerWorker(session time.Duration, run func(context.Context) error) workers.Worker {
	return pausedWorker(session+time.Second, 0, run)
}

// pausedWorker runs run, waits pause after a success and a jittered exponential backoff after a failure.
// progressInterval is the iteration length the worker progress tracker expects.
func pausedWorker(progressInterval, pause time.Duration, run func(context.Context) error) workers.Worker {
	return func(ctx context.Context) error {
		failures := 0
		for {
			finishProgress := workers.BeginIteration(ctx, progressInterval)
			err := run(ctx)
			if ctx.Err() != nil {
				finishProgress(nil)
				return ctx.Err()
			}
			finishProgress(err)
			wait := pause
			if err != nil {
				failures++
				wait = workers.FailureBackoff(progressInterval, failures)
			} else {
				failures = 0
			}
			if wait <= 0 {
				continue
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
}
