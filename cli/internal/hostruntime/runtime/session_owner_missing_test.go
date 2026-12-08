//go:build darwin || linux || windows

package runtime

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
)

// GO-4E: a service whose build has no session-owner record failed hostd with "identity or custody is invalid lstat
// …"; the failure must say the installation is incomplete and how to repair it.
func TestMissingSessionOwnerRecordNamesTheRepair(t *testing.T) {
	catalog := t.TempDir()
	_, err := productionSessionOwners(t.Context(), runtimeconfig.Config{StateRoot: t.TempDir()}, func(key string) string {
		if key == "PAPERBOAT_SESSION_OWNER_CATALOG" {
			return catalog
		}
		return ""
	})
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "run pb install again") {
		t.Fatalf("err = %v", err)
	}
}
