package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

func TestVerifyMachineControlRequestRejectsHelperCredentialWithoutFallback(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	helper, err := signer.SignCredential(mint.CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: "helper_1",
		JTI: "helper_jti_1", IssuedAt: now, ExpiresAt: now.Add(time.Hour),
		CredentialClass: "helper_identity", Scopes: []string{"helper:connect", "helper:renew"},
		EnvironmentID: "environment_1", HelperID: "helper_1", MachineID: "machine_1",
		KeyThumbprint: "sha256:helper",
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &EnrollmentService{signer: signer, issuer: "https://api.example.test", clock: func() time.Time { return now }}
	if _, err := service.VerifyMachineControlRequest(context.Background(), helper, []byte("proof"), "POST", "/v1/edge/private-access/grants", []byte(`{}`)); !errors.Is(err, ErrHelperProof) {
		t.Fatalf("helper credential error=%v, want ErrHelperProof", err)
	}
}

func TestMachineProofVerificationPreservesDatabaseFailures(t *testing.T) {
	store := openControlPlaneTestDB(t)
	now := time.Now().UTC()
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	machineCredential, err := signer.SignCredential(mint.CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: "machine_1",
		JTI: "machine_jti_1", IssuedAt: now, ExpiresAt: now.Add(time.Hour),
		CredentialClass: "machine_control", Scopes: []string{"machine:connect", "machine:renew"},
		EnvironmentID: "environment_1", MachineID: "machine_1", UserID: "user_1",
		KeyThumbprint: "sha256:test", InstallationGeneration: 1, SessionGeneration: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	helperCredential, err := signer.SignCredential(mint.CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: "helper_1",
		JTI: "helper_jti_1", IssuedAt: now, ExpiresAt: now.Add(time.Hour),
		CredentialClass: "helper_identity", Scopes: []string{"helper:connect", "helper:renew"},
		EnvironmentID: "environment_1", HelperID: "helper_1", MachineID: "machine_1", KeyThumbprint: "sha256:test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "")
	service.clock = func() time.Time { return now }
	for name, verify := range map[string]func() error{
		"machine-control verifier": func() error {
			_, err := service.VerifyMachineControlRequest(context.Background(), machineCredential, []byte("proof"), "POST", GrantPathForMachineProofTest, []byte(`{}`))
			return err
		},
		"machine verifier fallback": func() error {
			_, err := service.VerifyMachineRequest(context.Background(), machineCredential, []byte("proof"), "POST", GrantPathForMachineProofTest, []byte(`{}`))
			return err
		},
		"helper verifier": func() error {
			_, err := service.VerifyHelperRequest(context.Background(), helperCredential, []byte("proof"), "POST", GrantPathForMachineProofTest, []byte(`{}`))
			return err
		},
		"runtime observation verifier": func() error {
			return service.VerifyRuntimeObservation(context.Background(), machineCredential, []byte("proof"), []byte(`{}`), "environment_1", "machine_1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := verify(); err == nil || errors.Is(err, ErrHelperProof) {
				t.Fatalf("verification err=%v; want the underlying database failure, not an invalid-proof result", err)
			}
		})
	}
}

// A helper credential whose helper went with its machine (a revoke removes both in one transaction) answers the exact
// machine_not_active; a helper alone gone on a live machine answers helper_not_active (P8 #7: paperboatd removes the
// machine-wide recipe ENV only on the first).
func TestHelperCredentialSaysWhetherTheMachineOrTheHelperIsGone(t *testing.T) {
	store := openControlPlaneTestDB(t)
	now := time.Now().UTC()
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	environmentID := "env_p8_helper_" + uniqueScope(t)
	helperCredential, err := signer.SignCredential(mint.CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: "helper_p8",
		JTI: "helper_jti_p8", IssuedAt: now, ExpiresAt: now.Add(time.Hour),
		CredentialClass: "helper_identity", Scopes: []string{"helper:connect", "helper:renew"},
		EnvironmentID: environmentID, HelperID: "helper_p8_missing", MachineID: "machine_" + environmentID, KeyThumbprint: "sha256:test",
	})
	if err != nil {
		t.Fatal(err)
	}
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "")
	service.clock = func() time.Time { return now }
	verify := func() string {
		_, err := service.VerifyMachineRequest(context.Background(), helperCredential, []byte("proof"), "POST", "/v1/machine-recipe", []byte(`{}`))
		return ProofRejectionReason(err)
	}
	if got := verify(); got != "control_credential_invalid; helper machine_not_active" {
		t.Fatalf("no machine: reason %q", got)
	}
	ctx := context.Background()
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ('usr_test','workos_enrollment','enrollment@example.test','active') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,'usr_test') ON CONFLICT (id) DO UPDATE SET owner_user_id='usr_test'`, environmentID, "workspace_test"); err != nil {
		t.Fatal(err)
	}
	seedEnrollmentMachine(t, store, "usr_test", environmentID)
	if got := verify(); got != "control_credential_invalid; helper helper_not_active" {
		t.Fatalf("live machine without its helper: reason %q", got)
	}
}
