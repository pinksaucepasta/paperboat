package flowlog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

const (
	// maxPendingWrites bounds the log's writes running at once; laterTimeout bounds each.
	maxPendingWrites = 64
	laterTimeout     = 5 * time.Second
)

var errLogBusy = errors.New("too many network log writes are waiting")

// Later runs a write of the log beside what it records, which is already decided: logging never refuses, delays or
// holds a connection. A write that does not fit or fails is counted, reported as operation's and dropped.
func (s *Service) Later(ctx context.Context, operation string, write func(context.Context) error) {
	ctx = context.WithoutCancel(ctx)
	drop := func(err error) {
		err = fmt.Errorf("network log write dropped (%d so far): %w", s.dropped.Add(1), err)
		supportreport.CaptureFromContext(ctx, "paperboat-server", operation, "service_error", "machine_access_denied_audit_failed", err)
	}
	select {
	case s.writes <- struct{}{}:
	default:
		drop(errLogBusy)
		return
	}
	s.pending.Add(1)
	go func() {
		defer s.pending.Done()
		defer func() { <-s.writes }()
		bounded, cancel := context.WithTimeout(ctx, laterTimeout)
		defer cancel()
		if err := write(bounded); err != nil {
			drop(err)
		}
	}()
}

// Wait returns once the writes started by Later are over.
func (s *Service) Wait() { s.pending.Wait() }
