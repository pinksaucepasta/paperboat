//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
)

// hostBandwidthService owns one durable recorder across native generations and
// browser attachments. The stable host starts it before listeners and drains
// it after those listeners and their application handlers have stopped.
type hostBandwidthService struct {
	recorder *bandwidth.Recorder
	once     sync.Once
	err      error
}

func (s *hostBandwidthService) Start(context.Context) error { return nil }
func (s *hostBandwidthService) Shutdown(ctx context.Context) error {
	s.once.Do(func() {
		if s.recorder == nil {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err := s.recorder.Close(closeCtx)
		// Close persists the final counters before reporting them, and the next generation resumes delivery, so a
		// control-plane failure here (network refused, deadline) loses nothing; storage failures stay real.
		var staged interface{ DiagnosticStage() string }
		if errors.As(err, &staged) && staged.DiagnosticStage() == "control_request" {
			err = nil
		}
		s.err = err
	})
	return s.err
}

// The independent carrier hands pending usage to its replacement. Ordinary
// hosts retain their eager final-report contract in Shutdown.
func (s *hostBandwidthService) checkpoint(ctx context.Context) error {
	s.once.Do(func() {
		if s.recorder == nil {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		s.err = s.recorder.CheckpointAndClose(closeCtx)
	})
	return s.err
}
