//go:build linux || darwin

package sessionowner

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// Catalog.ReadAll fails past MaxCatalogEntries and every owner connection with it, so a publish that would reach the
// ceiling is refused (the old Catalog.Publish did): owners publish until MaxCatalogEntries-1 others exist, the next is
// refused and leaves no descriptor.
func TestPublishSessionsRefusesBeyondMaximum(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), shorttemp.Dir(t))) // the socket path stays under 100 bytes
	publish := func(i int) error {
		generation := fmt.Sprintf("%032x", i)
		d := covRuntimeSessionsDescriptor(t, generation, SessionsEndpoint(generation))
		if err := os.Chmod(d.RuntimeRoot, 0o700); err != nil { // an owner's runtime root is private to its account
			t.Fatal(err)
		}
		return PublishSessions(d)
	}
	for i := 1; i <= MaxCatalogEntries-1; i++ {
		if err := publish(i); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if err := publish(MaxCatalogEntries); !errors.Is(err, ErrInvalid) {
		t.Fatalf("publish beside %d other owners: %v, want ErrInvalid", MaxCatalogEntries-1, err)
	}
	if _, err := os.Stat(SessionsDescriptorPath(fmt.Sprintf("%032x", MaxCatalogEntries))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused owner left a descriptor: %v", err)
	}
}
