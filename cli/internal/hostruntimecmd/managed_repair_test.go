package hostruntimecmd

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

func TestRepairManagedHostIsRepairThenOnline(t *testing.T) {
	original := repairAdminDo
	t.Cleanup(func() { repairAdminDo = original })
	var sent []adminapi.Op
	repairAdminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request.Op)
		return adminapi.Response{OK: true}, nil
	}
	if err := RepairManagedHost(t.Context()); err != nil || len(sent) != 2 || sent[0] != adminapi.OpRepair || sent[1] != adminapi.OpOnline {
		t.Fatalf("err %v sent %v", err, sent)
	}
}
