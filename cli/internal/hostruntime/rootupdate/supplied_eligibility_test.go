package rootupdate

import (
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/releaseeligibility"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The update state an offline bundle is installed through leaves release selection unblocked: no
// deferral record appears.
func TestSuppliedBundleStatePreservesReleaseEligibility(t *testing.T) {
	for name, existing := range map[string]bool{"new": false, "existing": true} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, oldVersion)
			if !existing {
				if err := os.RemoveAll(statedir.UpdateDir()); err != nil {
					t.Fatal(err)
				}
			}
			(&bundleFake{version: newVersion, artifact: []byte("bundled binary"), signed: []byte("bundled binary")}).install(t)
			if _, err := New(h.deps).ApplySupplied(context.Background(), bundlePath(t), false); err != nil {
				t.Fatal(err)
			}
			store, err := releaseeligibility.NewFileStore(updatePath(deferralName))
			if err != nil {
				t.Fatal(err)
			}
			if _, present, err := store.CurrentDeferral(context.Background()); err != nil || present {
				t.Fatalf("the bundle install blocks release selection without a deferral: present=%v err=%v", present, err)
			}
			h.waitExit()
		})
	}
}
