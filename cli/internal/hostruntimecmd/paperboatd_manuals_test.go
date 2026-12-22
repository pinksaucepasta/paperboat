package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// L19: a root paperboatd refreshes the manual pages at every start (an update restarts it into the new release); a
// failure is logged and the service goes on; a non-root one never writes the system manual directory.
func TestPaperboatdRefreshesManualsAtRootStartOnly(t *testing.T) {
	for _, root := range []bool{true, false} {
		platform := &fakePlatform{root: root}
		stderr := &syncWriter{} // the product's goroutines write it too
		d := testPaperboatd(t, platform)
		d.stderr = stderr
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
					fmt.Fprintln(stderr, "stopped:", err)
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

// A container's first recipe pair starts paperboatd and binds at once: RecipeBind waits for the recipe service to
// start instead of answering "not running yet" (G-34 proof in a debian container).
func TestRecipeBindWaitsForTheRecipeServiceToStart(t *testing.T) {
	previous := recipeStartPoll
	t.Cleanup(func() { recipeStartPoll = previous })
	recipeStartPoll = time.Millisecond
	d := testPaperboatd(t, &fakePlatform{root: true})
	calls := 0
	d.recipeBind = func(ctx context.Context, _, _ string) error {
		if calls++; calls < 3 {
			return recipeenv.ErrNotRunning
		}
		if _, limited := ctx.Deadline(); limited {
			t.Fatal("the wait for the service limits the pairing itself: a slow one is cut off half way")
		}
		return nil
	}
	if _, err := d.RecipeBind(t.Context(), adminapi.RecipeBindArgs{Token: "pbr_x"}); err != nil || calls != 3 {
		t.Fatalf("err=%v after %d attempts", err, calls)
	}
	other := errors.New("not a recipe token")
	d.recipeBind = func(context.Context, string, string) error { calls++; return other }
	calls = 0
	if _, err := d.RecipeBind(t.Context(), adminapi.RecipeBindArgs{Token: "pbr_x"}); !errors.Is(err, other) || calls != 1 {
		t.Fatalf("other failure retried: err=%v attempts=%d", err, calls)
	}
}
