//go:build darwin

package machineservices

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

func TestSnapshotAsksAGuardThatHungUpOnceMore(t *testing.T) {
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
	defer restore()
	original := askGuard
	defer func() { askGuard = original; guardFailing.Store(false) }()
	for _, hungUp := range []error{io.EOF, net.ErrClosed} {
		guardFailing.Store(false)
		calls := 0
		askGuard = func(context.Context) ([]Service, error) {
			if calls++; calls == 1 {
				return nil, errors.Join(hungUp)
			}
			return []Service{{Port: 3000, Loopback: "127.0.0.1"}}, nil
		}
		services, err := snapshot(t.Context())
		if err != nil || calls != 2 || len(services) != 1 || services[0].Port != 3000 || len(faults) != 0 {
			t.Fatalf("%v: services=%v err=%v calls=%d faults=%+v", hungUp, services, err, calls, faults)
		}
	}
	calls := 0
	askGuard = func(context.Context) ([]Service, error) { calls++; return nil, io.EOF }
	_, _ = snapshot(t.Context()) // the socket table answers (or fails) for this user
	guardReports := 0
	for _, fault := range faults {
		if fault.Cause == "end_of_stream" {
			guardReports++
		}
	}
	if calls != 2 || guardReports != 1 {
		t.Fatalf("calls=%d guard reports=%d faults=%+v", calls, guardReports, faults)
	}
}

// A guard call the daemon itself canceled (its own shutdown, or a caller that gave up) is no guard failure.
func TestGuardCanceledCallIsNotReported(t *testing.T) {
	var faults []errorreport.Fault
	defer errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })()
	guardFailing.Store(false)
	defer guardFailing.Store(false)
	reportGuardFailure(t.Context(), errors.Join(context.Canceled, io.EOF))
	if len(faults) != 0 {
		t.Fatalf("a canceled guard call was reported: %+v", faults)
	}
}
