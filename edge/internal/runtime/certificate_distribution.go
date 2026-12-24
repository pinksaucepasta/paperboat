package runtime

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/tlscert"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

var (
	ErrCertificateWorkerInvalid = errors.New("invalid certificate distribution worker")
	ErrCertificateWorkerAction  = errors.New("certificate distribution action failed")
)

// CertificateDistributionWorker is the edge-side live distribution loop. It
// mutates the in-memory registry only after the control client has verified
// the server HMAC and the receiver has checked the complete generation
// binding. The worker acknowledges an action only after the local transition
// succeeds, so a lost ACK is safe to replay.
type CertificateDistributionWorker struct {
	reporter     *reporting.Reporter
	client       *control.CertificateDistributionClient
	receiver     *tlscert.DistributionReceiver
	nodeID       string
	processEpoch string
	interval     time.Duration

	mu      sync.Mutex
	running context.Context // what Start was given; nil before Start and after Shutdown
	paused  bool            // the other process of a hand-over has the certificate steps
	cancel  context.CancelFunc
	done    chan struct{}
	lastErr error
	refused refusals // only reconcile uses it, and one runs at a time
}

type CertificateDistributionWorkerConfig struct {
	Reporter     *reporting.Reporter
	Client       *control.CertificateDistributionClient
	Receiver     *tlscert.DistributionReceiver
	NodeID       string
	ProcessEpoch string
	Interval     time.Duration
}

func NewCertificateDistributionWorker(config CertificateDistributionWorkerConfig) (*CertificateDistributionWorker, error) {
	if config.Client == nil || config.Receiver == nil || config.NodeID == "" || config.ProcessEpoch == "" || config.Interval <= 0 {
		return nil, ErrCertificateWorkerInvalid
	}
	return &CertificateDistributionWorker{reporter: config.Reporter, client: config.Client, receiver: config.Receiver, nodeID: config.NodeID, processEpoch: config.ProcessEpoch, interval: config.Interval}, nil
}

func (w *CertificateDistributionWorker) Start(ctx context.Context) error {
	if w == nil || w.client == nil || w.receiver == nil || ctx == nil {
		return ErrCertificateWorkerInvalid
	}
	w.mu.Lock()
	paused := w.paused
	w.mu.Unlock()
	if !paused {
		// A refused step costs only its own certificate, as in the loop: the server knows from the answer.
		err := w.reconcile(ctx)
		if errors.Is(err, ErrCertificateWorkerAction) {
			observeWorkerFailure(ctx, w.reporter, "certificate_distribution", err)
		} else if err != nil && !errors.Is(err, control.ErrControlUnavailable) {
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running != nil {
		return ErrCertificateWorkerInvalid
	}
	w.running = ctx
	if !w.paused {
		w.loopLocked()
	}
	return nil
}

func (w *CertificateDistributionWorker) loopLocked() {
	workerCtx, cancel := context.WithCancel(w.running)
	done := make(chan struct{})
	w.cancel, w.done = cancel, done
	go func() {
		defer safego.Report()
		defer close(done)
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-ticker.C:
				if err := w.reconcile(workerCtx); err != nil && !errors.Is(err, context.Canceled) {
					w.mu.Lock()
					w.lastErr = err
					w.mu.Unlock()
					observeWorkerFailure(workerCtx, w.reporter, "certificate_distribution", err)
				}
			}
		}
	}()
}

// Pause ends the pulls, or keeps Start from pulling. During a hand-over both processes have the same epoch and the server
// takes each step's answer once, so neither takes one from the export of the certificates until it is clear who serves: a
// step answered by the process that goes would be lost, a revocation too. A step under way is cut; it stays with the
// server until it has an answer.
func (w *CertificateDistributionWorker) Pause() {
	w.mu.Lock()
	w.paused = true
	w.mu.Unlock()
	_ = w.stop(context.Background())
}

// Resume pulls again: the replacement when it has taken over, the serving process when it did not.
func (w *CertificateDistributionWorker) Resume() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.paused = false
	if w.running != nil && w.cancel == nil {
		w.loopLocked()
	}
}

func (w *CertificateDistributionWorker) stop(ctx context.Context) error {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	w.mu.Lock()
	if w.done == done {
		w.cancel, w.done = nil, nil
	}
	w.mu.Unlock()
	return nil
}

func (w *CertificateDistributionWorker) Shutdown(ctx context.Context) error {
	if w == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	w.mu.Lock()
	w.running = nil
	w.mu.Unlock()
	if err := w.stop(ctx); err != nil {
		return err
	}
	// The client owns a verifier copy of the control credential in addition to
	// the receiver's in-memory certificate registry. Wipe both on shutdown,
	// including the no-worker-started path used by partial construction.
	return errors.Join(w.receiver.Close(), w.client.Close())
}

func (w *CertificateDistributionWorker) LastError() error {
	if w == nil {
		return ErrCertificateWorkerInvalid
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastErr
}

func (w *CertificateDistributionWorker) reconcile(ctx context.Context) error {
	messages, leftOut, err := w.client.Pull(ctx, w.nodeID, w.processEpoch)
	if err != nil {
		return err
	}
	w.refused.report(ctx, w.reporter, "certificate_distribution", "certificate_messages_left_out", leftOut, control.ErrCertificateDistributionInvalid)
	defer func() {
		for index := range messages {
			tlscert.WipeDistributionEnvelope(&messages[index])
		}
	}()
	// A refused step costs only its own certificate. Without an answer from the server the others wait for the next pull.
	var failures []error
	for index := range messages {
		if err := w.apply(ctx, messages[index]); err != nil {
			failures = append(failures, err)
			if ctx.Err() != nil || errors.Is(err, control.ErrControlUnavailable) {
				break
			}
		}
	}
	return errors.Join(failures...)
}

func (w *CertificateDistributionWorker) apply(ctx context.Context, envelope tlscert.DistributionEnvelope) error {
	defer tlscert.WipeDistributionEnvelope(&envelope)
	var status string
	var applyErr error
	switch envelope.Action {
	case "stage":
		applyErr = w.receiver.StageAndReady(ctx, envelope)
		status = "ready"
	case "activate":
		applyErr = w.receiver.Activate(ctx, envelope)
		status = "active"
	case "retire":
		applyErr = w.receiver.Retire(ctx, envelope)
		status = "retired"
	case "revoke":
		applyErr = w.receiver.Revoke(ctx, envelope)
		status = "revoked"
	default:
		applyErr = ErrCertificateWorkerAction
	}
	if applyErr != nil {
		code := boundedCertificateWorkerCode(applyErr)
		// First, because a start failure's line shows the first text: which step, and why.
		refused := errors.New("certificate step refused: " + envelope.Action + ": " + code)
		if ackErr := w.client.Ack(ctx, envelope, "failed", code); ackErr != nil {
			return errors.Join(refused, ErrCertificateWorkerAction, applyErr, ackErr)
		}
		return errors.Join(refused, ErrCertificateWorkerAction, applyErr)
	}
	if err := w.client.Ack(ctx, envelope, status, ""); err != nil {
		return err
	}
	slog.Info("certificate_step_accepted", "action", envelope.Action, "certificate_id", envelope.CertificateID, "process_epoch", w.processEpoch, "pid", os.Getpid())
	return nil
}

func boundedCertificateWorkerCode(err error) string {
	if errors.Is(err, tlscert.ErrGenerationConflict) {
		return "generation_conflict"
	}
	if errors.Is(err, tlscert.ErrCertificateExpired) {
		return "certificate_expired"
	}
	if errors.Is(err, tlscert.ErrCertificateRevoked) {
		return "certificate_revoked"
	}
	return "certificate_action_failed"
}

var _ Component = (*CertificateDistributionWorker)(nil)
