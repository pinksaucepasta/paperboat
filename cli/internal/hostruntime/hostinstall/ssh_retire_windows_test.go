//go:build windows

package hostinstall

import (
	"context"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// Update matrix 12-05 S2/S5: a rolled-back update left PaperboatSshd-<failed version> Running. The rollback retires
// every sshd generation except the restored version's.
func TestRollbackRetiresFailedVersionSSHGeneration(t *testing.T) {
	oldList, oldRetire := listWindowsSSHGenerations, retireWindowsSSHGeneration
	t.Cleanup(func() { listWindowsSSHGenerations, retireWindowsSSHGeneration = oldList, oldRetire })
	from := installsource.Source{SHA256: strings.Repeat("a", 64)}
	to := installsource.Source{SHA256: strings.Repeat("b", 64)}
	listWindowsSSHGenerations = func(context.Context, string) ([]windowsopenssh.GenerationDescriptor, error) {
		return []windowsopenssh.GenerationDescriptor{{Generation: "from", Source: from}, {Generation: "to", Source: to}}, nil
	}
	var retired []string
	retireWindowsSSHGeneration = func(_ context.Context, d windowsopenssh.GenerationDescriptor) error {
		retired = append(retired, d.Generation)
		return nil
	}
	if err := retireWindowsSSHGenerationsExcept(context.Background(), "S-1-5-21-1", from); err != nil {
		t.Fatal(err)
	}
	if len(retired) != 1 || retired[0] != "to" {
		t.Fatalf("retired %v, want only the failed version's generation", retired)
	}
}
