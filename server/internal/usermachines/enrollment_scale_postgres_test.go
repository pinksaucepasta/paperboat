package usermachines

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// P0 (2026-10-26): since the machine list stopped allocating local address leases (05862b9b), a machine that
// never connected control sync had none, so it had no address and private access to it failed (14 machines on
// production). Pairing gives the machine its lease in the pairing transaction: it is listed with its address.
func TestPairedMachineHasALocalAddressLease(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	userID := "usr_pair_lease_" + suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+suffix, "pair-lease-"+suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ($1,$2,$3,'connected-test','active',100,1048576,now()-interval '1 hour',now()+interval '1 hour')`, "ume_pair_lease_"+suffix, userID, "sub_pair_lease_"+suffix); err != nil {
		t.Fatal(err)
	}
	service := New(store, audit.NewWriter(store), Policy{PairingLifetime: 10 * time.Minute, AllowedPlatforms: []string{"linux"}}, testSeatAuthorizer{})
	service.ConfigureInstallationEncryption("pair-lease-key")
	service.ConfigureMachineControl(nil, "https://api.example.test")
	service.ConfigureHelperEnrollment(func(context.Context, string, string, string, time.Duration) (HelperEnrollmentGrant, error) {
		return HelperEnrollmentGrant{EnrollmentID: "henr_pair_lease_" + suffix, HelperID: "helper_pair_lease_" + suffix, Credential: "pair-lease-credential", ExpiresAt: time.Now().UTC().Add(10 * time.Minute)}, nil
	})
	if err := service.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool)
	slots := make(map[int]bool)
	for i := range 100 {
		start, err := service.StartEnrollment(ctx, userID, fmt.Sprintf("idem-pair-lease-%s-%d", suffix, i))
		if err != nil {
			t.Fatal(err)
		}
		pairing, err := service.CreatePairing(ctx, PairingInput{EnrollmentToken: start.BootstrapToken, Verifier: fmt.Sprintf("pair-lease-verifier-%s-%d", suffix, i), Alias: fmt.Sprintf("fresh-%03d", i), Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: newIntegrationPublicIdentityKey(t), RuntimeVersions: json.RawMessage(`{"pb":"test"}`)})
		if err != nil {
			t.Fatal(err)
		}
		machine, err := service.Approve(ctx, userID, pairing.UserCode)
		if err != nil {
			t.Fatal(err)
		}
		var slot int
		if err := store.SQL().QueryRowContext(ctx, `SELECT address_slot FROM paperboat.control_sync_leases WHERE machine_id=$1`, machine.ID).Scan(&slot); err != nil {
			t.Fatalf("the paired machine %s has no local address lease: %v", machine.ID, err)
		}
		if ids[machine.ID] || slots[slot] {
			t.Fatal("pairing reused a machine or address")
		}
		ids[machine.ID], slots[slot] = true, true
	}
	started := time.Now()

	items, total, more, err := service.ListInventory(workspace.WithContext(ctx, workspace.Scope{ID: "personal"}), userID, InventoryOptions{Limit: 100})
	elapsed := time.Since(started)
	if err != nil || len(items) != 100 || total != 100 || more || elapsed >= time.Second {
		t.Fatalf("first list after 100 real pairings: %d of %d, more=%v, time=%v, err=%v", len(items), total, more, elapsed, err)
	}
	for _, item := range items {
		if !ids[item.ID] || item.AssignedIP == "" {
			t.Fatalf("listed unexpected/unleased machine %s", item.ID)
		}
		delete(ids, item.ID)
	}
	if len(ids) != 0 {
		t.Fatal("list omitted paired machines")
	}
	t.Logf("first list after 100 real pairings: %v", elapsed)
}

// Capacity test 2026-12-05: 3 of 20 machines enrolling at once got 500 (40001 from the approval after the claim had
// committed), then 409 on their identical retry. All 20 now pair, and an identical retry returns the same pairing.
func TestConcurrentEnrollmentPairingsAllSucceed(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	userID := "usr_pair_conc_" + suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+suffix, "pair-conc-"+suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ($1,$2,$3,'connected-test','active',100,1048576,now()-interval '1 hour',now()+interval '1 hour')`, "ume_pair_conc_"+suffix, userID, "sub_pair_conc_"+suffix); err != nil {
		t.Fatal(err)
	}
	service := New(store, audit.NewWriter(store), Policy{PairingLifetime: 10 * time.Minute, AllowedPlatforms: []string{"linux"}}, testSeatAuthorizer{})
	service.ConfigureInstallationEncryption("pair-conc-key")
	service.ConfigureMachineControl(nil, "https://api.example.test")
	service.ConfigureHelperEnrollment(func(_ context.Context, _, _, _ string, _ time.Duration) (HelperEnrollmentGrant, error) {
		return HelperEnrollmentGrant{EnrollmentID: "henr_pair_conc_" + suffix, HelperID: "helper_pair_conc_" + suffix, Credential: "pair-conc-credential", ExpiresAt: time.Now().UTC().Add(10 * time.Minute)}, nil
	})
	if err := service.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
		t.Fatal(err)
	}
	const n = 20
	inputs := make([]PairingInput, n)
	for i := range inputs {
		start, err := service.StartEnrollment(ctx, userID, fmt.Sprintf("idem-pair-conc-%s-%d", suffix, i))
		if err != nil {
			t.Fatal(err)
		}
		inputs[i] = PairingInput{EnrollmentToken: start.BootstrapToken, Verifier: fmt.Sprintf("pair-conc-verifier-%s-%d", suffix, i), Alias: fmt.Sprintf("conc-%03d", i), Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: newIntegrationPublicIdentityKey(t), RuntimeVersions: json.RawMessage(`{"pb":"test"}`)}
	}
	pairings := make([]Pairing, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Go(func() { pairings[i], errs[i] = service.CreatePairing(ctx, inputs[i]) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("pairing %d of %d concurrent: %v", i, n, err)
		}
	}
	again, err := service.CreatePairing(ctx, inputs[0])
	if err != nil || again.ID != pairings[0].ID || again.UserCode != pairings[0].UserCode || !again.ExpiresAt.Equal(pairings[0].ExpiresAt) {
		t.Fatalf("identical retry: %+v, %v; want %+v", again, err, pairings[0])
	}
	other := inputs[1]
	other.Verifier = "another-verifier-" + suffix
	if _, err := service.CreatePairing(ctx, other); err == nil {
		t.Fatal("a retry with another verifier resumed the claim")
	}
	// An approval that lost its serialization race releases the claim (failed_retryable, no failure code, no
	// machine); the same client's retry reopens and approves it. A named refusal stays refused.
	for _, code := range []sql.NullString{{}, {String: "machine_limit_reached", Valid: true}} {
		start, err := service.StartEnrollment(ctx, userID, "idem-pair-conc-release-"+suffix+code.String)
		if err != nil {
			t.Fatal(err)
		}
		in := inputs[0]
		in.EnrollmentToken, in.Verifier, in.PublicIdentityKey = start.BootstrapToken, "release-verifier-"+suffix+code.String, newIntegrationPublicIdentityKey(t)
		tokenHash := enrollmentTokenHash(in.EnrollmentToken)
		enrollment, err := store.Queries().GetBootstrapPairingForTokenUpdate(ctx, tokenHash[:])
		if err != nil {
			t.Fatal(err)
		}
		userCode, err := randomCode(8)
		if err != nil {
			t.Fatal(err)
		}
		verifier := sha256.Sum256([]byte(in.Verifier))
		text := func(v string) sql.NullString { return sql.NullString{String: v, Valid: true} }
		if _, err := store.Queries().ClaimBootstrapPairing(ctx, dbsqlc.ClaimBootstrapPairingParams{ID: enrollment.ID, VerifierHash: verifier[:], UserCode: text(userCode), RequestedAlias: text("released-" + code.String), Platform: text("linux"), Architecture: text("amd64"), WorkspaceRoot: text(in.WorkspaceRoot), RuntimeVersions: []byte(`{}`), PublicIdentityKey: text(in.PublicIdentityKey)}); err != nil {
			t.Fatal(err)
		}
		if n, err := store.Queries().FailBootstrapPairingApproval(ctx, dbsqlc.FailBootstrapPairingApprovalParams{PairingID: enrollment.ID, UserID: text(userID), FailedAt: time.Now().UTC(), FailureCode: code}); err != nil || n != 1 {
			t.Fatalf("release claim: %d, %v", n, err)
		}
		pairing, err := service.CreatePairing(ctx, in)
		if code.Valid {
			if !errors.Is(err, ErrEnrollmentTokenUsed) {
				t.Fatalf("retry after a %s refusal: %+v, %v", code.String, pairing, err)
			}
			continue
		}
		var state string
		if err == nil {
			err = store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.user_machine_pairings WHERE id=$1`, enrollment.ID).Scan(&state)
		}
		if err != nil || pairing.ID != enrollment.ID || pairing.UserCode != userCode || state != "approved" {
			t.Fatalf("retry after a lost approval race: %+v, state %q, %v", pairing, state, err)
		}
	}
}
