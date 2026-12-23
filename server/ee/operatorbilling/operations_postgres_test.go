package operatorbilling

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
)

// The payment actions waiting at Stripe are read by admins and billing staff only, filtered to one workspace.
func TestBillingOperationsAreReadByBillingStaffPostgres(t *testing.T) {
	store := testDB(t)
	ctx := t.Context()
	x := fmt.Sprint(time.Now().UnixNano())
	user, workspace, key := "ops_user_"+x, "personal:ops_user_"+x, "ops_key_"+x
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"billing", "operations", "support"} {
		exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test.invalid','x','active',$2)`, "operator_"+role+x, role)
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,role) VALUES($1,$1,$1||'@test.invalid','active','user')`, user)
	exec(`INSERT INTO paperboat.billing_workspaces(id,user_id) VALUES($1,$2)`, workspace, user)
	exec(`INSERT INTO paperboat.billing_workspace_operations(idempotency_key,workspace_id,actor_user_id,kind,request_hash,state) VALUES($1,$2,$3,'checkout','h','pending')`, key, workspace, user)
	reads := operator.NewService(store)
	Register(nil, reads)
	read := func(role string) (any, error) {
		return reads.Read(ctx, auth.User{ID: "operator_" + role + x}, "billing_operations", "state=pending&workspace="+strings.ReplaceAll(workspace, ":", "%3A"), "", 10)
	}
	got, err := read("billing")
	if err != nil {
		t.Fatal(err)
	}
	if page := got.(BillingOperationPage); page.Total != 1 || len(page.Operations) != 1 || page.Operations[0].ID != key || page.Operations[0].WorkspaceID != workspace {
		t.Fatalf("page = %+v", page)
	}
	for _, role := range []string{"operations", "support"} {
		if _, err := read(role); !errors.Is(err, operator.ErrForbidden) {
			t.Fatalf("%s read payment actions: %v", role, err)
		}
	}
}

func TestBillingOperationDoesNotExposeSensitiveFields(t *testing.T) {
	typ := reflect.TypeOf(BillingOperation{})
	for i := 0; i < typ.NumField(); i++ {
		name := strings.ToLower(typ.Field(i).Name)
		for _, forbidden := range []string{"providerid", "cipher", "secret", "token", "requesthash", "result", "error", "metadata", "endpoint", "connection", "config"} {
			if strings.Contains(name, forbidden) {
				t.Fatalf("%s exposes sensitive field %s", typ, typ.Field(i).Name)
			}
		}
	}
}
