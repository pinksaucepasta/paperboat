package tailnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// streakReports counts what one file reports through errorreport: failures and recoveries.
type streakReports struct {
	mu                 sync.Mutex
	failed, recoveries int
	kinds              []string // stage/cause/error of each failure, for the message
}

func recordStreakReports(t *testing.T, file string) *streakReports {
	t.Helper()
	reports := &streakReports{}
	t.Cleanup(errorreport.Install(nil))
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.SourceFile != file {
			return
		}
		reports.mu.Lock()
		defer reports.mu.Unlock()
		if f.Outcome == "success" {
			reports.recoveries++
		} else {
			reports.failed++
			reports.kinds = append(reports.kinds, f.Stage+"/"+f.Cause+"/"+fmt.Sprint(f.ErrorChain))
		}
	}))
	return reports
}

func (r *streakReports) expect(t *testing.T, failed, recoveries int, when string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != failed || r.recoveries != recoveries {
		t.Fatalf("%s: %d failures and %d recoveries reported, want %d and %d; failures %q", when, r.failed, r.recoveries, failed, recoveries, r.kinds)
	}
}

// A signed peer configuration that cannot be renewed leaves this machine's peers stale: 1000 failed renewals are
// one report, the renewal that ends them one recovery (Run used to drop every renewal error).
func TestRunReportsItsRenewalFailureStreakOnce(t *testing.T) {
	old := listenRelayProbe
	listenRelayProbe = func() (*net.UDPConn, error) { return nil, errors.New("no sockets on fake time") }
	t.Cleanup(func() { listenRelayProbe = old })
	// The process-wide log worker waits on a channel from outside any bubble: started inside one, it would never
	// count as durably blocked and fake time would stop (this test alone hung).
	_ = diagnosticlog.Flush(t.Context())
	synctest.Test(t, func(t *testing.T) {
		reports := recordStreakReports(t, "refresh.go")
		a, c, signer, _ := networkTestAuthority(t)
		var calls atomic.Int32
		renewed := "" // signed once, when the server is back: it answers the same configuration until that changes
		client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
			if calls.Add(1) <= 1000 {
				return "", errors.New("signed configuration unavailable")
			}
			if renewed == "" {
				next := untilReplaced(c)
				next.Generation += 2
				renewed = networkToken(t, signer, next)
			}
			return renewed, nil
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- a.Run(ctx, client) }()
		for calls.Load() <= 1000 {
			time.Sleep(time.Minute)
		}
		synctest.Wait()
		cancel()
		<-done
		reports.expect(t, 1, 1, "1000 failed renewals, then one that applied")
	})
}

// Every relay refusing this machine leaves it with no relay path: one report for the refused state however many
// sweeps it lasts, one recovery when a relay admits it again.
func TestEveryRelayRefusingIsReportedOncePerRefusedState(t *testing.T) {
	reports := recordStreakReports(t, "regional_recovery.go")
	_, r, engine := refusingRecovery(t)
	ctx, cancel := context.WithCancel(t.Context())
	go r.run(ctx)
	defer func() { cancel(); <-r.done }()
	denied := func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.status.Reason == "regional_admission_denied" }
	waitFor(t, 5*time.Second, "the refusal", denied)
	time.Sleep(3 * deniedBackoffCap / 2) // several refused sweeps on the fence's backoff
	reports.expect(t, 1, 0, "a refused state")
	engine.mu.Lock()
	engine.allow = true
	engine.mu.Unlock()
	// Admission, not a status change: a sweep inside the refusal backoff tries no relay and also leaves "denied".
	recovered := func() bool { reports.mu.Lock(); defer reports.mu.Unlock(); return reports.recoveries > 0 }
	for deadline := time.Now().Add(4 * deniedBackoffCap); !recovered(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.mu.Lock()
			status := r.status
			r.mu.Unlock()
			t.Fatalf("no recovery reported within %v of a relay admitting again; status %+v", 4*deniedBackoffCap, status)
		}
	}
	reports.expect(t, 1, 1, "admitted again")
}
