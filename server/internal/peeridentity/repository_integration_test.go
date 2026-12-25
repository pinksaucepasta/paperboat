package peeridentity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestSQLRepositoryBootstrapsRootAndCertificateAtomically(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run peer identity repository integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_")) + strconv.FormatInt(time.Now().UnixNano(), 10)
	userID, clientID := "peer_root_user_"+suffix, "peer_root_cli_"+suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_client_sessions (id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES ($1,$2,$3,'peer root test','desktop','test',ARRAY['machines:connect'],'active',$4,$4)`, clientID, userID, "client_"+suffix, now); err != nil {
		t.Fatal(err)
	}
	repository, err := NewSQLRepository(store, audit.NewWriter(store))
	if err != nil {
		t.Fatal(err)
	}
	service, _ := NewService(repository)
	rootPublic, rootPrivate, _ := ed25519.GenerateKey(nil)
	raw := signedFixture(t, rootPrivate, userID, wire.RoleCLI, clientID, 1, 1, now, now.Add(time.Hour))
	rootFingerprint := sha256.Sum256(rootPublic)
	request := BootstrapRequest{RegisterRequest: RegisterRequest{OperationID: "operation_bootstrap_" + suffix, UserID: userID, KeyID: keyIDForFingerprint(rootFingerprint), Certificate: raw, Expected: wire.Expected{AccountID: userID, Role: wire.RoleCLI, EndpointID: clientID, Generation: 1, Serial: 1}, ExpectedRootFingerprint: rootFingerprint, ExpectedCertificateFingerprint: sha256.Sum256(raw), ExpectedIssuedAt: now, ExpectedExpiresAt: now.Add(time.Hour), Now: now}, CLIClientSessionID: clientID, RootPublicKey: rootPublic}
	first, err := service.Bootstrap(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := service.Bootstrap(ctx, request)
	if err != nil || replay.Fingerprint != first.Fingerprint {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	otherPublic, otherPrivate, _ := ed25519.GenerateKey(nil)
	otherRaw := signedFixture(t, otherPrivate, userID, wire.RoleCLI, clientID, 1, 1, now, now.Add(time.Hour))
	conflict := request
	conflict.OperationID = "operation_bootstrap_conflict_" + suffix
	conflict.RootPublicKey = otherPublic
	conflict.Certificate = otherRaw
	otherFingerprint := sha256.Sum256(otherPublic)
	conflict.ExpectedRootFingerprint = otherFingerprint
	conflict.KeyID = keyIDForFingerprint(otherFingerprint)
	conflict.ExpectedCertificateFingerprint = sha256.Sum256(otherRaw)
	if _, err := service.Bootstrap(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting root error=%v", err)
	}
	var roots, certificates int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.account_e2ee_roots WHERE user_id=$1`, userID).Scan(&roots); err != nil {
		t.Fatal(err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.peer_endpoint_certificates WHERE user_id=$1`, userID).Scan(&certificates); err != nil {
		t.Fatal(err)
	}
	if roots != 1 || certificates != 1 {
		t.Fatalf("roots=%d certificates=%d", roots, certificates)
	}
}

func TestSQLRepositoryAuthenticatedMachineEnrollmentBindsSignerWithoutChangingAccountAuthority(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run peer identity repository integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_")) + strconv.FormatInt(time.Now().UnixNano(), 10)
	userID := "peer_fresh_user_" + suffix
	firstClientID, freshClientID := "peer_first_cli_"+suffix, "peer_fresh_cli_"+suffix
	machineID := "peer_fresh_machine_" + suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	firstPublic, _, _ := ed25519.GenerateKey(nil)
	firstFingerprint := sha256.Sum256(firstPublic)
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.account_e2ee_roots (user_id,public_key,fingerprint) VALUES ($1,$2,$3)`, userID, firstPublic, firstFingerprint[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.account_e2ee_keys (key_id,user_id,public_key,fingerprint,generation) VALUES ($1,$2,$3,$4,1)`, keyIDForFingerprint(firstFingerprint), userID, firstPublic, firstFingerprint[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,online,public_identity_key) VALUES ($1,$2,$3,'windows','amd64','C:\\Users\\Test','offline',false,$4)`, machineID, userID, "env_"+suffix, "identity_"+suffix); err != nil {
		t.Fatal(err)
	}
	for _, clientID := range []string{firstClientID, freshClientID} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_client_sessions (id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,user_machine_id,fresh_e2ee_bootstrap) VALUES ($1,$2,$3,'machine identity test','desktop','windows',ARRAY['machines:connect'],'active',$4,$4,$5,false)`, clientID, userID, "client_"+clientID, now, machineID); err != nil {
			t.Fatal(err)
		}
		// A CLI session's key is trusted while the session can refresh.
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_refresh_tokens (token_hash,cli_client_session_id,state,expires_at,created_at) VALUES ($1,$2,'active',$3,$4)`, "refresh_"+clientID, clientID, now.Add(24*time.Hour), now); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := NewSQLRepository(store, audit.NewWriter(store))
	if err != nil {
		t.Fatal(err)
	}
	service, _ := NewService(repository)
	freshPublic, freshPrivate, _ := ed25519.GenerateKey(nil)
	raw := signedFixture(t, freshPrivate, userID, wire.RoleCLI, freshClientID, 1, 1, now, now.Add(time.Hour))
	freshFingerprint := sha256.Sum256(freshPublic)
	request := BootstrapRequest{RegisterRequest: RegisterRequest{OperationID: "operation_fresh_bootstrap_" + suffix, UserID: userID, KeyID: keyIDForFingerprint(freshFingerprint), Certificate: raw, Expected: wire.Expected{AccountID: userID, Role: wire.RoleCLI, EndpointID: freshClientID, Generation: 1, Serial: 1}, ExpectedRootFingerprint: freshFingerprint, ExpectedCertificateFingerprint: sha256.Sum256(raw), ExpectedIssuedAt: now, ExpectedExpiresAt: now.Add(time.Hour), Now: now}, CLIClientSessionID: freshClientID, RootPublicKey: freshPublic, AllowRootReplacement: true}
	result, err := service.Bootstrap(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.KeyID != keyIDForFingerprint(freshFingerprint) {
		t.Fatalf("key id=%q", result.KeyID)
	}
	replayed, err := service.Bootstrap(ctx, request)
	if err != nil || replayed.Fingerprint != result.Fingerprint {
		t.Fatalf("exact retry=%+v err=%v", replayed, err)
	}
	otherPublic, otherPrivate, _ := ed25519.GenerateKey(nil)
	otherRaw := signedFixture(t, otherPrivate, userID, wire.RoleCLI, freshClientID, 1, 1, now, now.Add(time.Hour))
	otherFingerprint := sha256.Sum256(otherPublic)
	conflict := request
	conflict.OperationID = "operation_other_machine_key_" + suffix
	conflict.KeyID = keyIDForFingerprint(otherFingerprint)
	conflict.Certificate = otherRaw
	conflict.ExpectedRootFingerprint = otherFingerprint
	conflict.ExpectedCertificateFingerprint = sha256.Sum256(otherRaw)
	conflict.RootPublicKey = otherPublic
	if _, err := service.Bootstrap(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("second signing key for session err=%v", err)
	}
	var activeKeys, freshCertificates int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.account_e2ee_keys WHERE user_id=$1 AND revoked_at IS NULL`, userID).Scan(&activeKeys); err != nil {
		t.Fatal(err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.peer_endpoint_certificates WHERE user_id=$1 AND endpoint_id=$2 AND revoked_at IS NULL`, userID, freshClientID).Scan(&freshCertificates); err != nil {
		t.Fatal(err)
	}
	if activeKeys != 1 || freshCertificates != 1 {
		t.Fatalf("active keys=%d fresh certificates=%d", activeKeys, freshCertificates)
	}
	transportKeys, err := repository.ResolveTransportKeys(ctx, userID, now)
	if err != nil || len(transportKeys.Keys) != 1 || transportKeys.Keys[0].KeyID != keyIDForFingerprint(freshFingerprint) || !bytes.Equal(transportKeys.Keys[0].PublicKey, freshPublic) {
		t.Fatalf("fresh transport signer is not bound to the approved certificate: keys=%+v err=%v", transportKeys, err)
	}
}
