package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// The address of a deleted tunnel goes back to the workspace that had it, for a new tunnel and for an address change, and
// to nobody else; nothing of the deleted tunnel comes back with it.
func TestDeletedTunnelGivesItsAddressBackOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	other, otherHost := f.addAccount(t, "address")
	tail := strings.ReplaceAll(f.suffix, "_", "")
	label := "back" + tail[len(tail)-6:]
	name := label + ".tunnels.example.test"
	create := func(id, by, on string) error {
		key := id + "_" + f.suffix
		_, err := f.repository.Create(ctx, CreateRecord{OperationID: "op_" + key, TunnelID: key, StableEndpointID: testutil.EndpointID(key), StableEndpoint: "https://" + name, ChosenAddress: true,
			AccountID: by, Name: id, AccessMode: AccessPublic, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"},
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: by, AuditActorID: on, ActorType: "host", HostID: on,
			RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: on, AuditEventID: "aud_" + key})
		return err
	}
	remove := func(id string) {
		t.Helper()
		for _, query := range []string{`UPDATE paperboat.tunnels SET desired_state='deleted',deleted_at=now() WHERE id=$1`, `UPDATE paperboat.tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE tunnel_id=$1`} {
			if _, err := f.database.SQL().ExecContext(ctx, query, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	free := func(by string, want bool) {
		t.Helper()
		if check, err := f.repository.CheckNewAddress(ctx, by, name); err != nil || check.Free != want {
			t.Fatalf("%s sees the name free = %v, %v; want %v", by, check.Free, err, want)
		}
	}

	if err := create("first", account, host); err != nil {
		t.Fatal(err)
	}
	free(account, false)
	remove("first_" + f.suffix)
	free(other, false)
	if err := create("foreign", other, otherHost); !errors.Is(err, ErrSubdomainTaken) {
		t.Fatalf("another account takes the name: %v", err)
	}
	free(account, true)

	// Two at once: one gets it.
	errs := make(chan error, 2)
	for _, id := range []string{"second", "third"} {
		go func() { errs <- create(id, account, host) }()
	}
	a, b := <-errs, <-errs
	if (a == nil) == (b == nil) {
		t.Fatalf("both or neither got the name: %v, %v", a, b)
	}
	var live, routes int
	var owner string
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.tunnels WHERE stable_endpoint='https://'||$1 AND deleted_at IS NULL),
 (SELECT count(*) FROM paperboat.tunnel_routes WHERE match_hostname=$1 AND deleted_at IS NULL),(SELECT resource_id FROM paperboat.managed_hostnames WHERE hostname=$1)`, name).Scan(&live, &routes, &owner); err != nil || live != 1 || routes != 1 || owner == "first_"+f.suffix {
		t.Fatalf("live tunnels %d, live routes %d, owner %s, %v", live, routes, owner, err)
	}
	remove(owner)

	// An address change takes it too, and another account's does not.
	foreign := f.createTunnel(t, other, otherHost, "tun_back_other_"+f.suffix, "back-other-"+f.suffix)
	if _, err := f.changeAddress(t, other, foreign.Tunnel.ID, label, foreign.Tunnel.Generation); !errors.Is(err, ErrSubdomainTaken) {
		t.Fatalf("another account moves to the name: %v", err)
	}
	own := f.createTunnel(t, account, host, "tun_back_own_"+f.suffix, "back-own-"+f.suffix)
	if check, err := f.repository.CheckAddress(ctx, account, own.Tunnel.ID, label); err != nil || !check.Free {
		t.Fatalf("the workspace sees its old name free = %+v, %v", check, err)
	}
	if moved, err := f.changeAddress(t, account, own.Tunnel.ID, label, own.Tunnel.Generation); err != nil || moved.Tunnel.StableEndpoint != "https://"+name {
		t.Fatalf("the address change = %q, %v", moved.Tunnel.StableEndpoint, err)
	}
}
