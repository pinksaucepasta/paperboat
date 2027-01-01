package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

type pairingFixture struct {
	ctx    context.Context
	store  *db.DB
	suffix string
	exec   func(string, ...any)
}

func newPairingFixture(t *testing.T) pairingFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated VPS PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	return pairingFixture{ctx, store, fmt.Sprint(time.Now().UnixNano()), exec}
}

// openSeat is a plan without limits.
type openSeat struct{}

func (openSeat) ReserveUserMachineSeat(context.Context, *db.Tx, string) error { return nil }
func (openSeat) CheckWorkspaceBandwidthTx(context.Context, *db.Tx, string, time.Time) (bool, error) {
	return false, nil
}

// The pairing a token approves answers with the installation material; a client that lost that answer gets the same
// material with its verifier and key, and another key gets nothing.
func TestTokenPairingAnswersItsInstallation(t *testing.T) {
	f := newPairingFixture(t)
	service := usermachines.New(f.store, audit.NewWriter(f.store), usermachines.Policy{PairingLifetime: time.Minute, AllowedPlatforms: []string{"linux"}}, openSeat{})
	service.ConfigureInstallationEncryption("first-login-encryption")
	service.ConfigureMachineControl(nil, "https://api.example.test")
	service.ConfigureBootstrapCommand("pb machine bootstrap")
	if err := service.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
		t.Fatal(err)
	}
	service.ConfigureHelperEnrollment(func(context.Context, string, string, string, time.Duration) (usermachines.HelperEnrollmentGrant, error) {
		return usermachines.HelperEnrollmentGrant{EnrollmentID: "henr_first_" + f.suffix, HelperID: "hlp_first_" + f.suffix, Credential: "enrollment-credential", ExpiresAt: time.Now().UTC().Add(time.Minute)}, nil
	})
	owner := "first-login-" + f.suffix
	f.exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	f.exec(`INSERT INTO user_machine_entitlements(id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES($1,$1,$1,'connected-test','active',1,1048576,now()-interval '1 hour',now()+interval '1 hour')`, owner)
	enrollment, err := service.StartEnrollmentWithOptions(f.ctx, owner, owner, usermachines.EnrollmentOptions{Origin: auth.ByPerson()})
	if err != nil {
		t.Fatal(err)
	}
	key := func() string {
		public, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(public)
	}
	send := func(handler http.HandlerFunc, body map[string]any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)))
		var out struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return rec.Code, out.Data
	}
	verifier, public := fmt.Sprintf("first-login-verifier-0123456789-%s", f.suffix), key()
	status, pairing := send(userMachinePairings(service), map[string]any{"enrollment_token": enrollment.BootstrapToken, "verifier": verifier, "alias": "first", "platform": "linux", "architecture": "amd64", "workspace_root": "/workspace", "runtime_versions": map[string]string{"pb": "test"}, "public_identity_key": public})
	installation, _ := pairing["installation"].(map[string]any)
	if status != http.StatusCreated || installation["user_machine_id"] == nil || installation["enrollment_credential"] == nil {
		t.Fatalf("pairing status=%d, has installation=%t", status, installation != nil)
	}
	status, again := send(userMachineInstallationConsume(service), map[string]any{"verifier": verifier, "public_identity_key": public})
	if status != http.StatusOK || !reflect.DeepEqual(again, installation) {
		t.Fatalf("recovery status=%d, want the material of the lost answer", status)
	}
	if status, _ = send(userMachineInstallationConsume(service), map[string]any{"verifier": verifier, "public_identity_key": key()}); status == http.StatusOK {
		t.Fatal("another key received the installation material")
	}
	status, open := send(userMachinePairings(service), map[string]any{"verifier": verifier + "-open", "alias": "open", "platform": "linux", "architecture": "amd64", "workspace_root": "/workspace", "public_identity_key": key()})
	if status != http.StatusCreated || open["installation"] != nil {
		t.Fatalf("a pairing nobody approved: status=%d, has installation=%t", status, open["installation"] != nil)
	}
}
