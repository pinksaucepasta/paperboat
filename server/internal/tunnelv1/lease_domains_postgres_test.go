package tunnelv1

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// A temporary tunnel gets its custom hostnames with its creation or is not created, stopping it takes them off, and its
// owner may start again with the same ones at once.
func TestTemporaryTunnelCustomDomainsOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	// Two own domains on one temporary tunnel still count as one running tunnel.
	limits.SetForTest(t, limits.Free, func(l *limits.Limits) { l.Publications = 1 })
	account, machine := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	plain := strings.ReplaceAll(f.suffix, "_", "") // a host name takes no underscore
	base := "leased-" + plain + ".example.test"
	if _, err := f.database.SQL().ExecContext(t.Context(), `INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_leased"+plain, account, base); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SQL().ExecContext(t.Context(), `UPDATE paperboat.user_machines SET state='online',online=true WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	store, err := tunnelstore.New(f.database)
	if err != nil {
		t.Fatal(err)
	}
	store.ConfigureLeaseDomains(f.repository)
	create := func(id string, hostnames ...string) error {
		hash := sha256.Sum256([]byte(id))
		_, err := store.CreateTunnelLeaseV1(t.Context(), tunnelstore.CreateTunnelLeaseV1Input{
			OperationID: "op_" + id, LeaseID: id, AuditEventID: "aud_" + id, AccountID: account, ActorID: account, ActorType: "user",
			OwnerMachineID: machine, OwnerSessionID: "session_" + id, OwnerSessionKind: "foreground", TargetScheme: "http", TargetAddress: "127.0.0.1:3000",
			AccessMode: "public", Endpoint: "https://" + id + ".tunnels.example.test", LeaseDeadline: f.now.Add(time.Hour), RequestHash: hash[:],
			IdempotencyKey: "create:" + id, CorrelationID: "cor_" + id, RequestID: "req_" + id, SourceMachineID: machine, Now: f.now, Domains: hostnames,
		})
		return err
	}
	first, second := "leased-1-"+plain, "leased-2-"+plain
	if err := create(first, "app."+base, "app.elsewhere-"+plain+".example.test"); !errors.Is(err, workspacedomain.ErrNotCovered) {
		t.Fatalf("a hostname outside the workspace's domains: %v", err)
	}
	var left int
	if err := f.database.SQL().QueryRow(`SELECT (SELECT count(*) FROM paperboat.tunnels WHERE id=$1)+(SELECT count(*) FROM paperboat.tunnel_domains WHERE tunnel_id=$1)`, first).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows left of the refused tunnel, %v", left, err)
	}
	for _, id := range []string{first, second} {
		if err := create(id, "www."+base, "app."+base); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		domains, err := f.repository.leaseDomains(t.Context(), []string{id})
		if err != nil || len(domains[id]) != 2 {
			t.Fatalf("%s has domains %+v, %v; want two", id, domains[id], err)
		}
		hash := sha256.Sum256([]byte("stop:" + id))
		if _, err := store.StopTunnelLeaseV1(t.Context(), tunnelstore.StopTunnelLeaseV1Input{
			OperationID: "op_stop_" + id, AuditEventID: "aud_stop_" + id, AccountID: account, ActorID: account, ActorType: "user", TunnelID: id,
			OwnerMachineID: machine, OwnerSessionID: "session_" + id, ExpectedGeneration: 1, RequestHash: hash[:], IdempotencyKey: "stop:" + id,
			CorrelationID: "cor_stop_" + id, RequestID: "req_stop_" + id, SourceMachineID: machine, Now: f.now.Add(time.Second),
		}); err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
		if err := f.database.SQL().QueryRow(`SELECT count(*) FROM paperboat.tunnel_domains WHERE tunnel_id=$1 AND (deleted_at IS NULL OR certificate_state<>'revoked')`, id).Scan(&left); err != nil || left != 0 {
			t.Fatalf("%s keeps %d domains after its stop, %v", id, left, err)
		}
		if domains, err = f.repository.leaseDomains(t.Context(), []string{id}); err != nil || len(domains[id]) != 2 {
			t.Fatalf("%s no longer tells which names it gave up: %+v, %v", id, domains[id], err)
		}
	}
}
