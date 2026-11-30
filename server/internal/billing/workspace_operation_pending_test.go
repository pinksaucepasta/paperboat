package billing_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
)

// A second checkout or portal request with a new operation ID while the first is still pending (a double-click, or
// a retry after a provider timeout) hit billing_workspace_operation_pending with 23505 and returned 503
// billing_unavailable. It is now ErrCheckoutPending (409 billing_pending).
func TestSecondPendingCheckoutOrPortalIsPendingNotUnavailable(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	user, code := "usr_pending_op_"+x, "pending-op-plan-"+x
	insertUser(t, store, user, user+"@example.test")
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$2,'stripe',$3,$4,'personal_subscription','{}',true)`, "bp_pending_op_"+x, code, "prod_po_"+x, "price_po_"+x); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspace_operations WHERE workspace_id=$1`, "personal:"+user)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE id=$1`, "personal:"+user)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_products WHERE code=$1`, code)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
	})
	f := &workspaceStripeFake{checkoutTimeout: true}
	s := billing.NewWorkspaceService(store, f, "pending-key", billing.PortalConfigurations{Personal: "bpc_personal", Team: "bpc_team"})
	checkout := func(key string) error {
		_, err := s.Checkout(ctx, user, user+"@example.test", "", code, key, "https://example.test/success", "https://example.test/cancel", 1)
		return err
	}
	if err := checkout("checkout-a-" + x); !errors.Is(err, billing.ErrProviderOutcomeUnknown) {
		t.Fatalf("first checkout: %v", err)
	}
	if err := checkout("checkout-b-" + x); !errors.Is(err, billing.ErrCheckoutPending) {
		t.Fatalf("second checkout while the first is pending: %v, want ErrCheckoutPending", err)
	}
	f.portalTimeout = true
	if _, err := s.Portal(ctx, user, "", "portal-a-"+x, "https://example.test/account"); !errors.Is(err, billing.ErrProviderOutcomeUnknown) {
		t.Fatalf("first portal: %v", err)
	}
	if _, err := s.Portal(ctx, user, "", "portal-b-"+x, "https://example.test/account"); !errors.Is(err, billing.ErrCheckoutPending) {
		t.Fatalf("second portal while the first is pending: %v, want ErrCheckoutPending", err)
	}
}
