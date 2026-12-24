package servernodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func startUnenrolled(t *testing.T, instance string) (*Unenrolled, string, string) {
	t.Helper()
	return serveUnenrolled(t, instance, func(u *Unenrolled) http.Handler { return u })
}

func serveUnenrolled(t *testing.T, instance string, handler func(*Unenrolled) http.Handler) (*Unenrolled, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "node-config.json")
	u, code, err := NewUnenrolled("mumbai", instance, "127.0.0.1", "203.0.113.20", "v-test", "c-test", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(handler(u))
	srv.TLS = u.TLSConfig()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return u, code, strings.TrimPrefix(srv.URL, "https://")
}

// An operator claims a fresh node with its code: the node is recorded as registered, and only the node can
// read the delivered config (sealed to its key), which carries the shared database and its own identity.
// A replayed code, a wrong pin and an already used region/instance are refused.
func TestServerNodeEnrollmentDeliversSealedConfigOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	slot := fmt.Sprintf("slot-%02d", 1+time.Now().UnixNano()%64)
	id := "mumbai-" + slot
	cleanup := func() { _, _ = store.Pool().Exec(ctx, `DELETE FROM paperboat.control_server_nodes WHERE id=$1`, id) }
	cleanup()
	t.Cleanup(cleanup)

	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES('operator-test','operator-test@example.test','unused test login','active','admin') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}

	base := config.Default()
	base.Database.DSN = "postgres://primary.example.test/paperboat"
	base.Reporting.Region, base.Reporting.Instance = "helsinki", "slot-01"
	e := &Enroller{DB: store, Config: base, Dial: func(_ context.Context, a string) (string, error) { return a, nil }}

	u, code, addr := startUnenrolled(t, slot)
	pin, _, _ := parseCode(code)
	wrongPin := codePrefix + "." + b64(make([]byte, 32)) + code[len(codePrefix)+1+len(b64(pin)):]
	if _, err := e.Enroll(ctx, "operator-test", addr, wrongPin); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a code with the wrong pin was accepted: %v", err)
	}
	got, err := e.Enroll(ctx, "operator-test", addr, code)
	if err != nil || got.ID != id || got.State != "registered" || got.StartedAt.IsZero() || got.LastSeenAt.IsZero() {
		t.Fatalf("enroll: %+v %v", got, err)
	}
	select {
	case <-u.Claimed():
	default:
		t.Fatal("node not marked claimed")
	}
	info, err := os.Stat(u.BundlePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("bundle not stored owner-only: %v %v", info, err)
	}
	raw, _ := os.ReadFile(u.BundlePath)
	cfg := config.Default()
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.Database.DSN != base.Database.DSN || cfg.Reporting.Region != "mumbai" || cfg.Reporting.Instance != slot {
		t.Fatalf("bundle config: region %q instance %q dsn ok %v err %v", cfg.Reporting.Region, cfg.Reporting.Instance, cfg.Database.DSN == base.Database.DSN, err)
	}
	var state, host, public string
	var spki []byte
	if err := store.Pool().QueryRow(ctx, `SELECT state, endpoint_host, public_address, tls_spki_sha256 FROM paperboat.control_server_nodes WHERE id=$1`, id).Scan(&state, &host, &public, &spki); err != nil || state != "registered" || host != "127.0.0.1" || public != "203.0.113.20" || string(spki) != string(pin) {
		t.Fatalf("row: %s %s %v", state, host, err)
	}
	if _, err := e.Enroll(ctx, "operator-test", addr, code); !errors.Is(err, ErrUsed) {
		t.Fatalf("a claimed code was accepted again: %v", err)
	}
	_, code2, addr2 := startUnenrolled(t, slot)
	if _, err := e.Enroll(ctx, "operator-test", addr2, code2); !errors.Is(err, ErrUsed) {
		t.Fatalf("a second node took an enrolled region/instance: %v", err)
	}

	// Drain, then remove: a removed node cannot rejoin by heartbeating, actions on it conflict, and its slot
	// can be enrolled again.
	if s, err := Drain(ctx, store, "", id); err != nil || s.State != "draining" || s.PublicAddress != "203.0.113.20" {
		t.Fatalf("drain: %+v %v", s, err)
	}
	if s, err := Remove(ctx, store, "", id); err != nil || s.State != "removed" {
		t.Fatalf("remove: %+v %v", s, err)
	}
	if _, err := Drain(ctx, store, "", id); !errors.Is(err, ErrState) {
		t.Fatalf("drain of a removed node: %v", err)
	}
	if _, err := Remove(ctx, store, "", "missing-"+id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove of an unknown node: %v", err)
	}
	if err := Heartbeat(ctx, store, Node{ID: id, Region: "mumbai", Version: "v", Commit: "c", StartedAt: time.Now()}); !errors.Is(err, ErrRemoved) {
		t.Fatalf("a removed node rejoined: %v", err)
	}
	// The bundle may have arrived although the answer did not: the log says that it was sent and that it failed.
	_, broken, brokenAddr := serveUnenrolled(t, slot, func(u *Unenrolled) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == claimPath {
				http.Error(w, "gone", http.StatusBadGateway)
				return
			}
			u.ServeHTTP(w, r)
		})
	})
	if _, err := e.Enroll(ctx, "operator-test", brokenAddr, broken); err == nil {
		t.Fatal("an undelivered configuration counts as enrolled")
	}
	var events string
	if err := store.Pool().QueryRow(ctx, `SELECT string_agg(event_type||' '||coalesce(reason,''),',' ORDER BY cursor_sequence) FROM (SELECT * FROM paperboat.audit_events
 WHERE resource_type='node' AND resource_id=$1 AND actor_user_id='operator-test' ORDER BY cursor_sequence DESC LIMIT 2) e`, id).Scan(&events); err != nil || events != "node.enrolled ,node.removed configuration_not_delivered" {
		t.Fatalf("the failed delivery is recorded as %q %v", events, err)
	}
	_, code3, addr3 := startUnenrolled(t, slot)
	if got, err := e.Enroll(ctx, "operator-test", addr3, code3); err != nil || got.State != "registered" {
		t.Fatalf("re-enrolling a removed slot: %+v %v", got, err)
	}
}
