package adminapi

import (
	"context"
	"testing"
)

// The administrator-only operations are pinned literally: TestRoleMatrixPerOperation derives what it expects from
// Required, so a role lowered there would still pass it. A login user or another account is refused before the
// supervisor is called.
func TestAdministratorOnlyOperationsArePinned(t *testing.T) {
	for _, op := range []Op{OpUpdateFrom, OpUninstall, OpSetUser, OpRecipeBind, OpRecipeRemove, OpSetChannel, OpTrust} {
		if Required[op] != RoleAdmin {
			t.Errorf("Required[%s] = %q, want %q", op, Required[op], RoleAdmin)
		}
		for _, role := range []Role{RoleUser, RoleOther} {
			sup := &fakeSupervisor{}
			response := handle(context.Background(), as(role), Request{Op: op, Args: validArgs(op)}, sup, make(chan struct{}, 1))
			if response.OK || response.Code != CodeRoleRequired || response.RoleRequired != RoleAdmin || len(sup.called()) != 0 {
				t.Errorf("%s as %s: got %+v calls %v, want role_required (admin) without a call", op, role, response, sup.called())
			}
		}
	}
}
