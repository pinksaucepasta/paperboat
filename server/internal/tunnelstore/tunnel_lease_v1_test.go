package tunnelstore

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestTunnelLeaseTargetAndEndpointValidation(t *testing.T) {
	for _, address := range []string{
		"localhost", "http://localhost:3000", "user@127.0.0.1:3000", "127.0.0.1:not-a-port",
		"127.0.0.1:0", "127.0.0.1:65536", "10.0.0.1:3000", "127.0.0.1:3000/path", "127.0.0.1:3000?x=1",
	} {
		if ValidLeaseTargetV1("http", address, "public") {
			t.Errorf("accepted non-canonical or non-loopback target %q", address)
		}
	}
	for _, address := range []string{"127.0.0.1:3000", "[::1]:8443", "localhost:3000"} {
		if !ValidLeaseTargetV1("http", address, "public") {
			t.Errorf("rejected valid local target %q", address)
		}
	}
	for _, target := range []struct {
		scheme, address, access string
	}{
		{"h2c", "127.0.0.1:5000", "public"},
		{"unix", "/run/paperboat.sock", "public"},
		{"tcp", "10.0.0.4:5432", "private"},
		{"tcp", "[fd00::4]:5432", "private"},
		{"file", "0123456789abcdef", "public"},
		{"file", "0123456789abcdef", "private"},
	} {
		if !ValidLeaseTargetV1(target.scheme, target.address, target.access) {
			t.Errorf("rejected valid %s target %q (%s)", target.scheme, target.address, target.access)
		}
	}
	for _, target := range []struct {
		scheme, address, access string
	}{
		{"unix", "relative.sock", "public"},
		{"unix", "/run/../paperboat.sock", "public"},
		{"tcp", "10.0.0.4:5432", "public"},
		{"tcp", "192.0.2.4:5432", "private"},
		{"tcp", "example.test:5432", "private"},
		{"file", "/home/user/Paperboat Inbox/a.txt", "public"},
		{"file", "0123456789ABCDEF", "public"},
		{"file", "0123456789abcde", "public"},
	} {
		if ValidLeaseTargetV1(target.scheme, target.address, target.access) {
			t.Errorf("accepted invalid %s target %q (%s)", target.scheme, target.address, target.access)
		}
	}
	for _, endpoint := range []string{
		"https://abc.tunnel.example.test",
		"https://7abc.tunnel.example.test",
	} {
		if !validLeaseEndpoint(endpoint) {
			t.Errorf("rejected valid endpoint %q", endpoint)
		}
	}
	for _, endpoint := range []string{
		"https://tunnel-abc.tunnel.example.test",
		"https://abc.tunnel.example.test:443",
		"https://abc.tunnel.example.test/path",
		"https://user:pass@abc.tunnel.example.test",
		"https://abc_tunnel.tunnel.example.test",
	} {
		if validLeaseEndpoint(endpoint) {
			t.Errorf("accepted invalid or vanity endpoint %q", endpoint)
		}
	}
}

func TestValidLeaseHostHeaderV1(t *testing.T) {
	for _, test := range []struct {
		scheme, host string
		ok           bool
	}{
		{"http", "", true}, {"unix", "", true}, {"http", "app.example.test", true}, {"https", "localhost", true}, {"h2c", "10.0.0.1", true},
		{"unix", "app.example.test", false}, {"tcp", "app.example.test", false}, {"file", "app.example.test", false},
		{"http", "app.example.test:8080", false}, {"http", "http://app", false}, {"http", "a b", false},
	} {
		if got := ValidLeaseHostHeaderV1(test.scheme, test.host); got != test.ok {
			t.Errorf("ValidLeaseHostHeaderV1(%q, %q) = %v, want %v", test.scheme, test.host, got, test.ok)
		}
	}
}

func TestValidateTunnelLeaseRequiresAuditRequestIdentity(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	input := CreateTunnelLeaseV1Input{
		OperationID: "op_1", LeaseID: "prv_1", AuditEventID: "aud_1", AccountID: "acct_1", ActorID: "user_1", ActorType: "user",
		OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", TargetScheme: "http", TargetAddress: "127.0.0.1:3000",
		AccessMode: "public", Endpoint: "https://abc.tunnel.example.test", LeaseDeadline: now.Add(time.Hour),
		RequestHash: []byte(strings.Repeat("a", 32)), IdempotencyKey: "create_1", CorrelationID: "cor_1", Now: now,
	}
	if err := validateCreateTunnelLeaseV1(input); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing request ID error = %v, want ErrInvalidInput", err)
	}
	input.RequestID = "req_1"
	if err := validateCreateTunnelLeaseV1(input); err != nil {
		t.Fatalf("valid lease input rejected: %v", err)
	}
	if input.UserDeadline != (sql.NullTime{}) {
		t.Fatal("unexpected user deadline in validation fixture")
	}
}

func TestTranslateTunnelLeaseCreateErrorUsesEndpointConstraint(t *testing.T) {
	endpointError := &pgconn.PgError{Code: "23505", ConstraintName: "tunnels_standing_stable_endpoint"}
	if err := translateTunnelLeaseCreateError(endpointError); !errors.Is(err, ErrEndpointConflict) {
		t.Fatalf("endpoint constraint error = %v, want ErrEndpointConflict", err)
	}

	for _, err := range []error{
		&pgconn.PgError{Code: "23505", ConstraintName: "other_table_endpoint_key"},
		errors.New("duplicate key value violates unique constraint tunnels_standing_stable_endpoint"),
	} {
		if translated := translateTunnelLeaseCreateError(err); errors.Is(translated, ErrEndpointConflict) {
			t.Fatalf("unrelated error classified as endpoint conflict: %v", translated)
		}
	}
}
