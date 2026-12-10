//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// The boot service check asks paperboatd: it must answer and run the host child.
func TestSystemServiceScopeAsksPaperboatd(t *testing.T) {
	original := adminStatusCall
	t.Cleanup(func() { adminStatusCall = original })
	for name, c := range map[string]struct {
		status adminapi.Status
		err    error
		ok     bool
	}{
		"host running": {status: adminapi.Status{HostRunning: true}, ok: true},
		"host stopped": {status: adminapi.Status{}},
		"service down": {err: adminapi.ErrUnavailable},
	} {
		adminStatusCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
			if request.Op != adminapi.OpStatus {
				t.Fatalf("op %s", request.Op)
			}
			raw, _ := json.Marshal(c.status)
			return adminapi.Response{OK: c.err == nil, Result: raw}, c.err
		}
		scope, err := systemServiceScope(context.Background())
		if scope != "system" || (err == nil) != c.ok {
			t.Errorf("%s: scope %q err %v", name, scope, err)
		}
	}
}
