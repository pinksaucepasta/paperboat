//go:build linux || darwin

package sessionowner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// Catalog.ReadAll fails past MaxCatalogEntries and every owner connection with it, so an owner whose publish would
// reach the ceiling is refused (the old Catalog.Publish did), and one below it still publishes.
func TestPublishSessionsRefusesBeyondMaximum(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), shorttemp.Dir(t))) // the socket path stays under 100 bytes
	root := SessionsCatalogRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < MaxCatalogEntries; i++ { // MaxCatalogEntries-1 other generations
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%032x.json", i)), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self := strings.Repeat("f", 32)
	d := covRuntimeSessionsDescriptor(t, self, filepath.Join(statedir.RunDir(), "user", "sessions", self+".sock"))
	if err := PublishSessions(d); !errors.Is(err, ErrInvalid) {
		t.Fatalf("publish beside %d other owners: %v, want ErrInvalid", MaxCatalogEntries-1, err)
	}
	if err := os.Remove(filepath.Join(root, fmt.Sprintf("%032x.json", 1))); err != nil {
		t.Fatal(err)
	}
	if err := PublishSessions(d); err != nil {
		t.Fatalf("publish beside %d other owners: %v", MaxCatalogEntries-2, err)
	}
}
