package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// L19: a root paperboatd refreshes the manual pages at every start (an update restarts it into the new release); a
// failure is logged and the service goes on; a non-root one never writes the system manual directory.
func TestPaperboatdRefreshesManualsAtRootStartOnly(t *testing.T) {
	for _, root := range []bool{true, false} {
		platform := &fakePlatform{root: root}
		var stderr bytes.Buffer
		d := testPaperboatd(t, platform)
		d.stderr = &stderr
		d.failClosed = func(context.Context) error { return nil }
		d.notifyReady = func() error { return nil }
		d.runGuard = func(ctx context.Context, _ machineguard.Config) error { <-ctx.Done(); return nil }
		var runs atomic.Int32
		d.refreshManuals = func() error { runs.Add(1); return errors.New("read-only file system") }
		ctx, cancel := context.WithCancel(t.Context())
		var background sync.WaitGroup
		start := func(_ string, fn func(context.Context) error) {
			background.Add(1)
			go func() {
				defer background.Done()
				if err := fn(ctx); err != nil {
					fmt.Fprintln(&stderr, "stopped:", err)
				}
			}()
		}
		d.startInOrder(ctx, start)
		waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
		cancel()
		background.Wait()
		if want := map[bool]int32{true: 1, false: 0}[root]; runs.Load() != want {
			t.Fatalf("root=%v: manuals refreshed %d times, want %d", root, runs.Load(), want)
		}
	}
}
