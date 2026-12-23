package controlplane

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

func TestHelperEnrollmentExchangeIsSingleUseAndKeyBound(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	environmentID := "env_enrollment_" + uniqueScope(t)
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ('usr_test','workos_enrollment','enrollment@example.test','active') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,'usr_test') ON CONFLICT (id) DO UPDATE SET owner_user_id='usr_test'`, environmentID, "workspace_test"); err != nil {
		t.Fatal(err)
	}
	seedEnrollmentMachine(t, store, "usr_test", environmentID)
	privateKey := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	signer, err := mint.New([]mint.Key{{ID: "enrollment-test", PrivateKey: privateKey}}, "enrollment-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "enrollment-test-encryption-key")
	service.clock = func() time.Time { return now }
	operationKey := "issue:" + environmentID
	grant, err := service.Issue(ctx, "usr_test", operationKey, environmentID, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := service.Issue(ctx, "usr_test", operationKey, environmentID, 5*time.Minute)
	if err != nil || replay != grant {
		t.Fatalf("issuance replay = %#v, %v; want %#v", replay, err, grant)
	}
	// The elevated installer pins account_id (the machine owner) against the managed SSH CA set's owner_account_id.
	if enrollment, err := signer.VerifyCredential(grant.Credential, "https://api.example.test", "helper_enrollment", now); err != nil || enrollment.AccountID != "usr_test" {
		t.Fatalf("enrollment credential account = %q, %v", enrollment.AccountID, err)
	}
	if _, err := service.Issue(ctx, "usr_test", operationKey, environmentID, 6*time.Minute); !errors.Is(err, ErrUsageOperationConflict) {
		t.Fatalf("conflicting issuance error = %v", err)
	}
	var ciphertext []byte
	if err := store.SQL().QueryRowContext(ctx, `SELECT grant_ciphertext FROM paperboat.control_helper_enrollments WHERE id=$1`, grant.EnrollmentID).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), grant.Credential) {
		t.Fatal("stored enrollment grant contains plaintext credential")
	}
	helperPrivate := enrollmentTestPrivateKey(environmentID)
	helperPublic := helperPrivate.Public().(ed25519.PublicKey)
	identity, err := service.Exchange(ctx, grant.Credential, helperPublic)
	if err != nil {
		t.Fatal(err)
	}
	if identity.EnvironmentID != environmentID || identity.HelperID != grant.HelperID || identity.Credential == "" {
		t.Fatalf("identity = %#v", identity)
	}
	claims, err := signer.VerifyCredential(identity.Credential, "https://api.example.test", "helper_identity", now)
	thumbprint := sha256.Sum256(helperPublic)
	if err != nil || claims.HelperID != grant.HelperID || claims.KeyThumbprint != "sha256:"+base64.RawURLEncoding.EncodeToString(thumbprint[:]) {
		t.Fatalf("identity claims = %#v, %v", claims, err)
	}
	replayed, err := service.Exchange(ctx, grant.Credential, helperPublic)
	if err != nil || replayed.HelperID != identity.HelperID || replayed.MachineID != identity.MachineID || replayed.Credential == identity.Credential {
		t.Fatalf("same-key exchange replay = %#v, %v; first = %#v", replayed, err, identity)
	}
	otherPublic := ed25519.NewKeyFromSeed([]byte(strings.Repeat("z", ed25519.SeedSize))).Public().(ed25519.PublicKey)
	if _, err := service.Exchange(ctx, grant.Credential, otherPublic); !errors.Is(err, ErrEnrollmentUsed) {
		t.Fatalf("different-key replay error = %v", err)
	}
	renewNow := now.Add(30 * 24 * time.Hour)
	service.clock = func() time.Time { return renewNow }
	renewBody := []byte(`{"operation_id":"helper-renew-operation-01"}`)
	renewHash := sha256.Sum256(renewBody)
	renewClaims := HelperProofClaims{HelperID: identity.HelperID, EnvironmentID: environmentID, OperationID: "helper-renew-operation-01", Nonce: proofTestNonce(), Method: "POST", Path: "/v1/helper-identity-renewals", BodySHA256: base64.RawURLEncoding.EncodeToString(renewHash[:]), IssuedAt: renewNow, ExpiresAt: renewNow.Add(time.Minute)}
	renewPayload, _ := json.Marshal(renewClaims)
	renewProof, _ := json.Marshal(helperProofEnvelope{Algorithm: "EdDSA", Payload: base64.RawURLEncoding.EncodeToString(renewPayload), Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(helperPrivate, renewPayload))})
	renewed, err := service.Renew(ctx, renewProof, renewBody)
	if err != nil || renewed.Credential == identity.Credential || !renewed.ExpiresAt.After(identity.ExpiresAt) {
		t.Fatalf("renewed identity = %#v, %v", renewed, err)
	}
	renewedReplay, err := service.Renew(ctx, resignHelperProof(renewClaims, helperPrivate), renewBody)
	if err != nil || renewedReplay != renewed {
		t.Fatalf("renewal replay = %#v, %v", renewedReplay, err)
	}
	var renewalCiphertext []byte
	if err := store.SQL().QueryRowContext(ctx, `SELECT identity_ciphertext FROM paperboat.helper_identity_renewals WHERE helper_id=$1`, identity.HelperID).Scan(&renewalCiphertext); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(renewalCiphertext, []byte(renewed.Credential)) {
		t.Fatal("stored renewal contains plaintext credential")
	}
	replacement, err := service.ReplaceHelper(ctx, "usr_test", "replace-helper-01:"+environmentID, environmentID, grant.HelperID, "default")
	if err != nil || replacement.ConnectorGeneration != 2 {
		t.Fatalf("replacement = %#v, %v", replacement, err)
	}
	replacementReplay, err := service.ReplaceHelper(ctx, "usr_test", "replace-helper-01:"+environmentID, environmentID, grant.HelperID, "default")
	if err != nil || replacementReplay != replacement {
		t.Fatalf("replacement replay = %#v, %v", replacementReplay, err)
	}
	if _, err := service.ReplaceHelper(ctx, "usr_test", "replace-helper-02:"+environmentID, environmentID, grant.HelperID, "default"); !errors.Is(err, ErrUsageOperationConflict) {
		t.Fatalf("replacement conflict = %v", err)
	}
}

func TestMachineControlRequestRejectsSupersededAndRevokedSessions(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	suffix := uniqueScope(t)
	userID, machineID, environmentID := "usr_mc_"+suffix, "mch_mc_"+suffix, "env_mc_"+suffix
	publicKey, privateKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+suffix, suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,installation_generation) VALUES ($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,$4,3)`, machineID, userID, environmentID, base64.RawURLEncoding.EncodeToString(publicKey)); err != nil {
		t.Fatal(err)
	}
	for generation, values := range []struct{ operation, jti string }{{"machine-control-old-" + suffix, "mcc_old_" + suffix}, {"machine-control-current-" + suffix, "mcc_current_" + suffix}} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_control_renewals (operation_id,machine_id,installation_generation,credential_jti,issued_at,expires_at,session_generation,superseded_at) VALUES ($1,$2,3,$3,$4,$5,$6,$7)`, values.operation, machineID, values.jti, now.Add(time.Duration(generation)*time.Minute), now.Add(time.Hour), generation+1, func() any {
			if generation == 0 {
				return now.Add(-time.Hour)
			}
			return nil
		}()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_control_sessions (machine_id,installation_generation,session_generation,operation_id,credential_jti,issued_at,expires_at) VALUES ($1,3,2,$2,$3,$4,$5)`, machineID, "machine-control-current-"+suffix, "mcc_current_"+suffix, now.Add(time.Minute), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	thumbprint := sha256.Sum256(publicKey)
	sign := func(jti string, generation int64) string {
		t.Helper()
		token, err := signer.SignCredential(mint.CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: machineID, JTI: jti, IssuedAt: now, ExpiresAt: now.Add(time.Hour), CredentialClass: "machine_control", Scopes: []string{"machine:connect", "machine:renew"}, EnvironmentID: environmentID, MachineID: machineID, UserID: userID, KeyThumbprint: "sha256:" + base64.RawURLEncoding.EncodeToString(thumbprint[:]), InstallationGeneration: 3, SessionGeneration: generation})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	body := []byte(`{"route_id":"route_1"}`)
	digest := sha256.Sum256(body)
	proofClaims := canonicalMachineProofClaims{MachineID: machineID, EnvironmentID: environmentID, InstallationGeneration: 3, OperationID: "private-access-operation-1", Nonce: proofTestNonce(), Method: "POST", Path: GrantPathForMachineProofTest, BodySHA256: base64.RawURLEncoding.EncodeToString(digest[:]), IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
	payload, _ := json.Marshal(proofClaims)
	proof, _ := json.Marshal(helperProofEnvelope{Algorithm: "EdDSA", Payload: base64.RawURLEncoding.EncodeToString(payload), Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(privateKey, payload))})
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "")
	service.clock = func() time.Time { return now }
	if _, err := service.VerifyMachineControlRequest(ctx, sign("mcc_old_"+suffix, 1), proof, "POST", GrantPathForMachineProofTest, body); !errors.Is(err, ErrHelperProof) || ProofRejectionReason(err) != "control_session_superseded" {
		// Golden run 2026-12-17: an active machine's replaced credential read machine_not_active, which the recipe
		// route answers as "machine removed" (its client then deletes the ENV).
		t.Fatalf("superseded credential err=%v reason=%q", err, ProofRejectionReason(err))
	}
	claims, err := service.VerifyMachineControlRequest(ctx, sign("mcc_current_"+suffix, 2), proof, "POST", GrantPathForMachineProofTest, body)
	if err != nil || claims.CredentialJTI != "mcc_current_"+suffix || claims.SessionGeneration != 2 {
		t.Fatalf("current claims=%+v err=%v", claims, err)
	}
	// A request built with the credential a renewal just replaced is still in flight when the renewal commits:
	// accepted within the grace, refused after it (2026-11-12 canary-b).
	freshProof := func() []byte {
		claims := proofClaims
		claims.Nonce = proofTestNonce()
		payload, _ := json.Marshal(claims)
		out, _ := json.Marshal(helperProofEnvelope{Algorithm: "EdDSA", Payload: base64.RawURLEncoding.EncodeToString(payload), Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(privateKey, payload))})
		return out
	}
	setSuperseded := func(at time.Time) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.machine_control_renewals SET superseded_at=$2 WHERE machine_id=$1 AND credential_jti=$3`, machineID, at, "mcc_old_"+suffix); err != nil {
			t.Fatal(err)
		}
	}
	setSuperseded(now.Add(-5 * time.Second))
	if claims, err := service.VerifyMachineControlRequest(ctx, sign("mcc_old_"+suffix, 1), freshProof(), "POST", GrantPathForMachineProofTest, body); err != nil || claims.SessionGeneration != 1 {
		t.Fatalf("credential replaced 5 s ago refused: %+v %v", claims, err)
	}
	setSuperseded(now.Add(-time.Minute))
	if _, err := service.VerifyMachineControlRequest(ctx, sign("mcc_old_"+suffix, 1), freshProof(), "POST", GrantPathForMachineProofTest, body); !errors.Is(err, ErrHelperProof) || ProofRejectionReason(err) != "control_session_superseded" {
		t.Fatalf("credential replaced a minute ago err=%v reason=%q", err, ProofRejectionReason(err))
	}
	// The events wait: the machine and its session are read once, then taken from memory until they change.
	hub := machineevents.NewHub(store.Pool(), store.Direct())
	service.RememberWaitIdentities(hub)
	listenCtx, stopListening := context.WithCancel(ctx)
	defer stopListening()
	listening := hub.Watch("wait-identity-test")
	defer listening.Close()
	go func() {
		for listenCtx.Err() == nil {
			_ = hub.ListenFor(listenCtx, 10*time.Second)
		}
	}()
	if woken, err := listening.Wait(ctx, 10*time.Second); err != nil || !woken {
		t.Fatalf("the hub did not listen: %v", err)
	}
	wait := func(jti string, generation int64) (reads int64, err error) {
		t.Helper()
		var statements atomic.Int64
		store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
			statements.Add(1)
			return ctx, func(string) {}
		})
		defer store.SetQueryObserver(nil)
		claims, err := service.VerifyMachineWait(ctx, sign(jti, generation), freshProof(), "POST", GrantPathForMachineProofTest, body)
		if err == nil && (claims.MachineID != machineID || claims.CredentialJTI != jti || claims.SessionGeneration != generation) {
			t.Fatalf("wait claims = %+v", claims)
		}
		return statements.Load(), err
	}
	refusedSoon := func(jti string, generation int64, reason string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			_, err := wait(jti, generation)
			// The refusal is VerifyMachineRequest's, which names the control credential's reason first and then its own.
			if errors.Is(err, ErrHelperProof) && strings.HasPrefix(ProofRejectionReason(err), reason) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("wait of %s: %v (%q), want %s", jti, err, ProofRejectionReason(err), reason)
			}
		}
	}
	setSuperseded(now.Add(-5 * time.Second))
	for range 2 { // accepted for the seconds after its renewal, never remembered
		if reads, err := wait("mcc_old_"+suffix, 1); err != nil || reads == 0 {
			t.Fatalf("just replaced credential: %d reads, %v; want it read each time", reads, err)
		}
	}
	setSuperseded(now.Add(-time.Minute))
	if _, err := wait("mcc_old_"+suffix, 1); ProofRejectionReason(err) == "" {
		t.Fatalf("a replaced credential outlived its grace: %v", err)
	}
	if reads, err := wait("mcc_current_"+suffix, 2); err != nil || reads == 0 {
		t.Fatalf("first wait: %d reads, %v", reads, err)
	}
	if reads, err := wait("mcc_current_"+suffix, 2); err != nil || reads != 0 {
		t.Fatalf("second wait: %d statements, %v; want none", reads, err)
	}
	forged := bytes.Replace(freshProof(), []byte(`"signature":"`), []byte(`"signature":"AAAA`), 1)
	if _, err := service.VerifyMachineWait(ctx, sign("mcc_current_"+suffix, 2), forged, "POST", GrantPathForMachineProofTest, body); !errors.Is(err, ErrHelperProof) {
		t.Fatalf("a remembered machine's forged proof: %v", err)
	}
	set := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	set(`UPDATE paperboat.user_machines SET seat_state='released' WHERE id=$1`, machineID)
	refusedSoon("mcc_current_"+suffix, 2, "machine_not_active")
	set(`UPDATE paperboat.user_machines SET seat_state='occupied' WHERE id=$1`, machineID)
	if _, err := wait("mcc_current_"+suffix, 2); err != nil {
		t.Fatal(err)
	}
	set(`UPDATE paperboat.machine_control_sessions SET issued_at=$2::timestamptz-interval '1 hour',expires_at=$2 WHERE machine_id=$1`, machineID, now.Add(-time.Second))
	refusedSoon("mcc_current_"+suffix, 2, "control_session_superseded")
	set(`UPDATE paperboat.machine_control_sessions SET expires_at=$2 WHERE machine_id=$1`, machineID, now.Add(time.Hour))
	if _, err := wait("mcc_current_"+suffix, 2); err != nil {
		t.Fatal(err)
	}
	stopListening() // the stream is lost: nothing is taken from memory
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if reads, err := wait("mcc_current_"+suffix, 2); err != nil {
			t.Fatal(err)
		} else if reads != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("waits are still answered from memory without a LISTEN session")
		}
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET revoked_at=$2,state='revoked',online=false WHERE id=$1`, machineID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := service.VerifyMachineControlRequest(ctx, sign("mcc_current_"+suffix, 2), proof, "POST", GrantPathForMachineProofTest, body); !errors.Is(err, ErrHelperProof) || ProofRejectionReason(err) != "machine_not_active" {
		t.Fatalf("revoked credential err=%v reason=%q", err, ProofRejectionReason(err))
	}
}

const GrantPathForMachineProofTest = "/v1/edge/private-access/grants"

func TestHelperEnrollmentReissuesExpiredCredentialForSamePendingHelper(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 22, 8, 0, 0, 0, time.UTC)
	environmentID := "env_reissue_expired_" + uniqueScope(t)
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ('usr_test','workos_reissue','reissue@example.test','active') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,'usr_test')`, environmentID, "workspace_reissue"); err != nil {
		t.Fatal(err)
	}
	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "enrollment-test-encryption-key")
	service.clock = func() time.Time { return now }
	first, err := service.Issue(ctx, "usr_test", "reissue-first:"+environmentID, environmentID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service.clock = func() time.Time { return now.Add(2 * time.Minute) }
	second, err := service.Issue(ctx, "usr_test", "reissue-second:"+environmentID, environmentID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if second.HelperID != first.HelperID || second.EnrollmentID == first.EnrollmentID || second.Credential == first.Credential {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	var firstState string
	if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.control_helper_enrollments WHERE id=$1`, first.EnrollmentID).Scan(&firstState); err != nil || firstState != "revoked" {
		t.Fatalf("first state=%q err=%v", firstState, err)
	}
	var helperCount int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.control_helpers WHERE environment_id=$1`, environmentID).Scan(&helperCount); err != nil || helperCount != 1 {
		t.Fatalf("helper count=%d err=%v", helperCount, err)
	}
}

func TestHelperEnrollmentRejectsExpiredCredentialBeforeMutation(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	environmentID := "env_expired_enrollment"
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ('usr_test','workos_enrollment','enrollment@example.test','active') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,'workspace_test','usr_test') ON CONFLICT (id) DO UPDATE SET owner_user_id='usr_test'`, environmentID); err != nil {
		t.Fatal(err)
	}
	privateKey := ed25519.NewKeyFromSeed([]byte(strings.Repeat("x", ed25519.SeedSize)))
	signer, err := mint.New([]mint.Key{{ID: "enrollment-test", PrivateKey: privateKey}}, "enrollment-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "enrollment-test-encryption-key")
	service.clock = func() time.Time { return now }
	grant, err := service.Issue(ctx, "usr_test", "issue:"+environmentID, environmentID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service.clock = func() time.Time { return now.Add(2 * time.Minute) }
	helperPublic := ed25519.NewKeyFromSeed([]byte(strings.Repeat("h", ed25519.SeedSize))).Public().(ed25519.PublicKey)
	if _, err := service.Exchange(ctx, grant.Credential, helperPublic); !errors.Is(err, ErrEnrollmentInvalid) {
		t.Fatalf("expired exchange error = %v", err)
	}
}

func TestEnsureBootGrantReplacesExpiredGrantAndStopsAfterEnrollment(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	environmentID := "env_boot_grant_" + uniqueScope(t)
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ('usr_test','workos_boot_grant','boot-grant@example.test','active') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$1,'usr_test')`, environmentID); err != nil {
		t.Fatal(err)
	}
	seedEnrollmentMachine(t, store, "usr_test", environmentID)
	signer, err := mint.New([]mint.Key{{ID: "boot-grant-test", PrivateKey: ed25519.NewKeyFromSeed([]byte(strings.Repeat("b", ed25519.SeedSize)))}}, "boot-grant-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "boot-grant-encryption-key")
	service.clock = func() time.Time { return now }
	first, err := service.EnsureBootGrant(ctx, "usr_test", "hosted-create:"+environmentID, environmentID, time.Minute)
	if err != nil || first.Credential == "" {
		t.Fatalf("first grant = %#v, %v", first, err)
	}
	service.clock = func() time.Time { return now.Add(2 * time.Minute) }
	replacement, err := service.EnsureBootGrant(ctx, "usr_test", "hosted-create:"+environmentID, environmentID, time.Minute)
	if err != nil || replacement.Credential == "" || replacement.EnrollmentID == first.EnrollmentID {
		t.Fatalf("replacement grant = %#v, %v", replacement, err)
	}
	var firstState string
	if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.control_helper_enrollments WHERE id=$1`, first.EnrollmentID).Scan(&firstState); err != nil || firstState != "revoked" {
		t.Fatalf("first grant state = %q, %v", firstState, err)
	}
	helperKey := enrollmentTestPrivateKey(environmentID)
	if _, err := service.Exchange(ctx, replacement.Credential, helperKey.Public().(ed25519.PublicKey)); err != nil {
		t.Fatal(err)
	}
	afterEnrollment, err := service.EnsureBootGrant(ctx, "usr_test", "hosted-create:"+environmentID, environmentID, time.Minute)
	if err != nil || afterEnrollment.Credential != "" {
		t.Fatalf("post-enrollment grant = %#v, %v", afterEnrollment, err)
	}
}

func TestEnsureBootGrantConcurrentCallsReplayOneGrant(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	environmentID := "env_boot_concurrent_" + uniqueScope(t)
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ('usr_test','workos_boot_concurrent','boot-concurrent@example.test','active') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$1,'usr_test')`, environmentID); err != nil {
		t.Fatal(err)
	}
	signer, err := mint.New([]mint.Key{{ID: "boot-concurrent-test", PrivateKey: ed25519.NewKeyFromSeed([]byte(strings.Repeat("c", ed25519.SeedSize)))}}, "boot-concurrent-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service := NewEnrollmentService(store, signer, nil, "https://api.example.test", "boot-concurrent-encryption-key")
	service.clock = func() time.Time { return time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC) }
	const callers = 8
	grants := make(chan EnrollmentGrant, callers)
	errs := make(chan error, callers)
	var start sync.WaitGroup
	start.Add(1)
	for range callers {
		go func() {
			start.Wait()
			grant, err := service.EnsureBootGrant(ctx, "usr_test", "hosted-create:"+environmentID, environmentID, time.Minute)
			grants <- grant
			errs <- err
		}()
	}
	start.Done()
	var enrollmentID string
	for range callers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		grant := <-grants
		if enrollmentID == "" {
			enrollmentID = grant.EnrollmentID
		} else if grant.EnrollmentID != enrollmentID {
			t.Fatalf("grant IDs differ: %q and %q", enrollmentID, grant.EnrollmentID)
		}
	}
	var pending int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.control_helper_enrollments WHERE environment_id=$1 AND state='pending' AND revoked_at IS NULL`, environmentID).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending enrollments=%d err=%v", pending, err)
	}
}

func seedEnrollmentMachine(t *testing.T, store interface{ SQL() *sql.DB }, userID, environmentID string) {
	t.Helper()
	if _, err := store.SQL().ExecContext(context.Background(), `
		INSERT INTO paperboat.user_machines
		  (id,user_id,environment_id,platform,architecture,workspace_root)
		VALUES ($1,$2,$3,'linux','unknown','/workspace')
		ON CONFLICT (environment_id) DO NOTHING`,
		"machine_"+environmentID, userID, environmentID); err != nil {
		t.Fatal(err)
	}
}

func enrollmentTestPrivateKey(scope string) ed25519.PrivateKey {
	seed := sha256.Sum256([]byte("enrollment-test:" + scope))
	return ed25519.NewKeyFromSeed(seed[:])
}
