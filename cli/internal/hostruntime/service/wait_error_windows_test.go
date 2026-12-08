//go:build windows

package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/sys/windows/svc"
)

// Windows test machine's upgrade hung with a carrier in StartPending and the install said only "context deadline exceeded".
func TestWindowsServiceWaitErrorNamesTheStuckService(t *testing.T) {
	err := windowsServiceWaitError("PaperboatCarrier-x-g2", svc.StartPending, svc.Running, context.DeadlineExceeded)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cause lost: %v", err)
	}
	for _, want := range []string{"PaperboatCarrier-x-g2", "start pending", "sc.exe queryex"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q missing from %q", want, err)
		}
	}
}

// GO-34: a restore wait that hit its own deadline while SCM still says StartPending gets one more bounded wait;
// a terminal wrong state or a caller cancellation does not.
func TestWindowsServiceWaitRetriesOnlyAPendingDeadline(t *testing.T) {
	for _, tc := range []struct {
		have, want svc.State
		cause      error
		retry      bool
	}{
		{svc.StartPending, svc.Running, context.DeadlineExceeded, true},
		{svc.StopPending, svc.Stopped, context.DeadlineExceeded, true},
		{svc.Stopped, svc.Running, context.DeadlineExceeded, false},
		{svc.StartPending, svc.Stopped, context.DeadlineExceeded, false},
		{svc.StartPending, svc.Running, context.Canceled, false},
	} {
		if got := windowsServiceWaitRetriable(tc.have, tc.want, tc.cause); got != tc.retry {
			t.Fatalf("%v -> %v (%v) retry = %v", tc.have, tc.want, tc.cause, got)
		}
	}
}
