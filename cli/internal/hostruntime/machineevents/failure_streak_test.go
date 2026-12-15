package machineevents_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// While waits fail, revocations and inventory changes stop arriving: 1000 failed waits are one report (it was an
// observation only, never an exception), the wait that gets through one recovery.
func TestFailedWaitsAreReportedOncePerStreak(t *testing.T) {
	_ = diagnosticlog.Flush(t.Context()) // start the log worker outside the bubble (see tailnet's streak test)
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var failed, recovered int
		t.Cleanup(errorreport.Install(nil))
		t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
			if f.SourceFile != "machineevents.go" {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if f.Outcome == "success" {
				recovered++
			} else {
				failed++
			}
		}))
		var waits atomic.Int32
		hub, err := machineevents.NewWithWaiter(func(ctx context.Context, _ map[machineevents.Topic]int64) (map[machineevents.Topic]int64, error) {
			switch n := waits.Add(1); {
			case n <= 1000:
				return nil, errors.New("event stream unreadable")
			case n == 1001:
				return map[machineevents.Topic]int64{machineevents.TopicPreviews: 1}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		hub.Subscribe(machineevents.TopicPreviews)
		if err := hub.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		for waits.Load() <= 1001 {
			time.Sleep(time.Minute)
		}
		synctest.Wait()
		if err := hub.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if failed != 1 || recovered != 1 {
			t.Fatalf("1000 failed waits then one delivered: %d failures, %d recoveries reported; want 1 and 1", failed, recovered)
		}
	})
}
