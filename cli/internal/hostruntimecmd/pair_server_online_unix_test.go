//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// fakeHostAdmin answers paperboatd's admin operations; status answers come from onStatus with the call's number.
func fakeHostAdmin(t *testing.T, onStatus func(int) (adminapi.Status, error)) *int {
	t.Helper()
	old := adminCall
	t.Cleanup(func() { adminCall = old })
	statuses := 0
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op != adminapi.OpStatus {
			return adminapi.Response{OK: true}, nil
		}
		statuses++
		status, err := onStatus(statuses)
		if err != nil {
			return adminapi.Response{}, err
		}
		result, _ := json.Marshal(status)
		return adminapi.Response{OK: true, Result: result}, nil
	}
	return &statuses
}

// pb pair says done only once the server sees the new host online. The host child is ready long before (its work
// socket listens first), and the old host's goodbye receipt (generation 3, the last hostd before the restart) can land
// after the restart returned: neither counts; the new hostd's receipt (generation 4) does. Mutation: return on
// host_ready alone, or accept a receipt of the old generation (>= instead of >), and pair returns at the first status.
func TestRestartEnrolledHostWaitsForServerOnline(t *testing.T) {
	stateRoot := t.TempDir()
	writeWorkerBoot(t, stateRoot, 3)
	statuses := fakeHostAdmin(t, func(n int) (adminapi.Status, error) {
		switch n {
		case 1:
			writeServerHeartbeat(t, stateRoot, 3) // the old host's late goodbye
		case 3:
			writeWorkerBoot(t, stateRoot, 4)
			writeServerHeartbeat(t, stateRoot, 4)
		}
		return adminapi.Status{HostReady: true, Online: true}, nil
	})
	if err := restartEnrolledHost(t.Context(), stateRoot); err != nil {
		t.Fatal(err)
	}
	if *statuses != 3 {
		t.Fatalf("pair returned after %d status answers, want 3 (the first after the new host's receipt)", *statuses)
	}
}

// The new hostd may record its start before paperboatd's answer to the restart is read: it is still the new one.
func TestRestartEnrolledHostKnowsAHostThatStartedAtOnce(t *testing.T) {
	stateRoot := t.TempDir()
	writeWorkerBoot(t, stateRoot, 3)
	fakeHostAdmin(t, func(int) (adminapi.Status, error) { return adminapi.Status{HostReady: true, Online: true}, nil })
	answer := adminCall
	adminCall = func(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op == adminapi.OpRestartHost {
			writeWorkerBoot(t, stateRoot, 4)
			writeServerHeartbeat(t, stateRoot, 4)
		}
		return answer(ctx, request)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := restartEnrolledHost(ctx, stateRoot); err != nil {
		t.Fatal(err)
	}
}

// A ready host the server never sees online fails pair within the existing bound, naming that step and pb doctor,
// even when the last status calls fail (the deadline cuts them). Mutation: keep host_ready only per poll (the
// review's loop-local status) and the error says the host never became ready.
func TestRestartEnrolledHostServerNeverSeesOnline(t *testing.T) {
	fakeHostAdmin(t, func(n int) (adminapi.Status, error) {
		if n == 1 {
			return adminapi.Status{HostReady: true, Online: true}, nil
		}
		return adminapi.Status{}, context.DeadlineExceeded
	})
	ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := restartEnrolledHost(ctx, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "the Paperboat server has not seen this machine online after enrollment") || !strings.Contains(err.Error(), "run `pb doctor`") {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("pair waited %s past its bound", elapsed)
	}
}

// A host on a slow disk takes longer than one window in all but keeps getting further: the pair waits for it. One that
// stops getting further is given up after one window.
func TestRestartEnrolledHostWaitsWhileTheHostProgresses(t *testing.T) {
	old := hostProgressWindow
	t.Cleanup(func() { hostProgressWindow = old })
	hostProgressWindow = 1500 * time.Millisecond
	stateRoot := t.TempDir()
	started := time.Now()
	fakeHostAdmin(t, func(int) (adminapi.Status, error) {
		elapsed := time.Since(started)
		if elapsed > time.Second {
			writeWorkerBoot(t, stateRoot, 1)
		}
		if elapsed > 3*time.Second {
			writeServerHeartbeat(t, stateRoot, 1)
		}
		return adminapi.Status{HostReady: elapsed > 2*time.Second, Online: true}, nil
	})
	if err := restartEnrolledHost(t.Context(), stateRoot); err != nil {
		t.Fatalf("a host that kept getting further was given up: %v", err)
	}
	fakeHostAdmin(t, func(int) (adminapi.Status, error) { return adminapi.Status{Online: true}, nil })
	started = time.Now()
	if err := restartEnrolledHost(t.Context(), t.TempDir()); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 4*time.Second {
		t.Fatalf("a host that never started: %v after %s", err, time.Since(started))
	}
}

// A pairing timeout names the readiness probe still pending and tags the error report with it (old
// checkBootstrapWorkerReadyNamed, 5de27f71b6 bootstrap_unix.go:405); the first failure is kept beside the last.
func TestRestartEnrolledHostTimeoutNamesThePendingProbe(t *testing.T) {
	for name, tc := range map[string]struct {
		ready bool
		probe string
		key   string
	}{
		"host never ready":         {false, probeHelperHealth, "helper_health"},
		"server never sees online": {true, probeServerHeartbeat, "server_heartbeat"},
	} {
		t.Run(name, func(t *testing.T) {
			firstRefusal := errors.New("first status refused")
			fakeHostAdmin(t, func(n int) (adminapi.Status, error) {
				if n == 1 {
					return adminapi.Status{}, firstRefusal
				}
				return adminapi.Status{HostReady: tc.ready, Online: true}, nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
			defer cancel()
			err := restartEnrolledHost(ctx, t.TempDir())
			var probe *readinessProbeError
			if !errors.As(err, &probe) || probe.Probe != tc.probe || probe.DiagnosticReadinessProbe() != tc.key {
				t.Fatalf("err = %v, want the pending probe %q", err, tc.probe)
			}
			if !strings.Contains(err.Error(), tc.probe) || !errors.Is(err, firstRefusal) {
				t.Fatalf("err = %v: it must name the probe and keep the first failure", err)
			}
		})
	}
}
