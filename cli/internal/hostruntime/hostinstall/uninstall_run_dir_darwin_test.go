package hostinstall

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
)

// sudo pb uninstall removes /var/run/paperboat, which install created: removeFixedTree checks its ancestors for root
// (trustedUID in system mode). Stock macOS ships /private/var/run root:daemon 0775; daemon is a root-only group
// (ownerpath.RootOnlyGroup), so the folder is removed instead of "Left /var/run/paperboat in place".
func TestRootUninstallMayRemoveTheMacOSRunDirectory(t *testing.T) {
	if err := ownerpath.CheckAncestors("/var/run/paperboat", 0); err != nil {
		t.Fatalf("uninstall would leave /var/run/paperboat: %v", err)
	}
}
