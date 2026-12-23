package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

type machineLeaseReadinessFixture struct {
	database                                *db.DB
	account, machine, leased, suffix, token string
	private                                 ed25519.PrivateKey
	router                                  http.Handler
}

func newMachineLeaseReadinessFixture(t *testing.T) machineLeaseReadinessFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	account, machine, leased := "read_account_"+suffix, "read_machine_"+suffix, "read_tunnel_"+suffix
	t.Cleanup(func() {
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM paperboat.tunnels WHERE account_id=$1`, account)
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, account)
	})
	for _, entry := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, []any{account}},
		{`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root) VALUES($1,$2,$1,'linux','amd64','/workspace')`, []any{machine, account}},
	} {
		if _, err := database.SQL().ExecContext(ctx, entry.q, entry.args...); err != nil {
			t.Fatal(err)
		}
	}
	testutil.LeasedTunnel{ID: leased, Host: "readiness-" + suffix + ".tunnel.example.test", Account: account, Machine: machine}.Insert(t, database.SQL())
	repository, err := tunnelstore.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service, err := tunnellease.NewService(repository, tunnellease.Config{EndpointDomain: "tunnel.example.test", CursorKey: bytes.Repeat([]byte("r"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clear(private) })
	now := time.Now().UTC()
	jti := "identity_" + suffix
	if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET public_identity_key=$2,seat_state='occupied' WHERE id=$1`, machine, base64.RawURLEncoding.EncodeToString(public)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_control_renewals(operation_id,machine_id,installation_generation,credential_jti,issued_at,expires_at,session_generation) VALUES($1,$2,1,$1,$3,$4,1)`, jti, machine, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_control_sessions(machine_id,installation_generation,session_generation,operation_id,credential_jti,issued_at,expires_at) SELECT machine_id,installation_generation,session_generation,operation_id,credential_jti,issued_at,expires_at FROM paperboat.machine_control_renewals WHERE operation_id=$1`, jti); err != nil {
		t.Fatal(err)
	}
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	thumbprint := sha256.Sum256(public)
	token, err := signer.SignCredential(mint.CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: machine, JTI: jti, IssuedAt: now, ExpiresAt: now.Add(time.Hour), CredentialClass: "machine_control", Scopes: []string{"machine:connect", "machine:renew"}, EnvironmentID: machine, MachineID: machine, UserID: account, KeyThumbprint: "sha256:" + base64.RawURLEncoding.EncodeToString(thumbprint[:]), InstallationGeneration: 1, SessionGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	identities := controlplane.NewEnrollmentService(database, signer, nil, "https://api.example.test", "")
	router := NewRouter(Options{TunnelLeases: service, RuntimeIdentity: identities})
	return machineLeaseReadinessFixture{database, account, machine, leased, suffix, token, private, router}
}

func TestMachineLeaseReadinessGetPostgres(t *testing.T) {
	f := newMachineLeaseReadinessFixture(t)
	database, router, private := f.database, f.router, f.private
	account, machine, leased, suffix, token := f.account, f.machine, f.leased, f.suffix, f.token
	ctx := context.Background()
	path := "/v1/tunnels/" + leased + "/readiness"
	read := func(signed bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if signed {
			digest := sha256.Sum256(nil)
			proofNow := time.Now().UTC()
			payload, _ := json.Marshal(map[string]any{"machine_id": machine, "environment_id": machine, "installation_generation": 1, "operation_id": "readiness_" + suffix, "nonce": proofTestNonce(), "method": http.MethodGet, "path": path, "body_sha256": base64.RawURLEncoding.EncodeToString(digest[:]), "issued_at": proofNow, "expires_at": proofNow.Add(time.Minute)})
			proof, _ := json.Marshal(map[string]string{"alg": "EdDSA", "payload": base64.RawURLEncoding.EncodeToString(payload), "signature": base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, payload))})
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("X-Paperboat-Machine-Identity", token)
			request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("readiness GET status=%d want=%d", response.Code, want)
		}
		return response
	}
	read(false, 401)
	for _, reason := range []string{"", "stopped", "expired", "owner_lost"} {
		if reason != "" {
			leased = f.leased + "_" + reason
			testutil.LeasedTunnel{ID: leased, Host: strings.ReplaceAll(reason, "_", "-") + "-" + suffix + ".tunnel.example.test", Account: account, Machine: machine, EndReason: reason}.Insert(t, database.SQL())
			path = "/v1/tunnels/" + leased + "/readiness"
		}
		response := read(true, 200)
		var body struct {
			Data tunnellease.Tunnel `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		expected := map[string]string{"": "allocating", "stopped": "stopped", "expired": "expired", "owner_lost": "owner_disconnected"}[reason]
		if body.Data.ID != leased || body.Data.State != expected || response.Header().Get("ETag") != tunnelapi.ETag("tunnel", leased, 1) || response.Header().Get("Cache-Control") != "no-store, no-transform" {
			t.Fatal("readiness did not return canonical state/ETag")
		}
	}
	foreign := f.leased + "_other"
	testutil.LeasedTunnel{ID: foreign, Host: "foreign-" + suffix + ".tunnel.example.test", Account: account, Machine: testutil.PublicationMachine(t, database.SQL(), account)}.Insert(t, database.SQL())
	path = "/v1/tunnels/" + foreign + "/readiness"
	read(true, 403)
	path = "/v1/tunnels/" + leased + "/readiness"
	if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET revoked_at=now() WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	read(true, 401)
}
