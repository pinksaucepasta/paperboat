package hostruntimecmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// repairAdminDo is a seam for tests.
var repairAdminDo = adminclient.Do

// RepairManagedHost asks paperboatd to repair (directories, ownership, host child restart) and to go online. No
// sudo and no persisted-transaction replay: the service does the work; a stopped service is answered with the exact
// command that starts it.
func RepairManagedHost(ctx context.Context) error {
	if ctx == nil {
		return context.Canceled
	}
	if _, err := repairAdminDo(ctx, adminapi.Request{Op: adminapi.OpRepair}); err != nil {
		return err
	}
	_, err := repairAdminDo(ctx, adminapi.Request{Op: adminapi.OpOnline})
	return err
}
