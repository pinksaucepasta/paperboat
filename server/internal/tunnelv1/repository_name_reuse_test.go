package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A deleted tunnel frees its name at once; a live one still holds it (found on a real account: a tunnel deleted hours
// earlier answered tunnel_name_conflict on re-create).
func TestDeletedTunnelFreesItsNameOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	first := f.createTunnel(t, account, host, "tun_reuse_a_"+f.suffix, "reuse-name")
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnels SET desired_state='deleted', deleted_at=now() WHERE id=$1`, first.Tunnel.ID); err != nil {
		t.Fatal(err)
	}
	second := f.createTunnel(t, account, host, "tun_reuse_b_"+f.suffix, "reuse-name")
	if second.Tunnel.ID == first.Tunnel.ID {
		t.Fatalf("the second tunnel reused the first one's row: %s", second.Tunnel.ID)
	}
	tunnelID := "tun_reuse_c_" + f.suffix
	hash := sha256.Sum256([]byte("create:" + tunnelID))
	endpointID := testutil.EndpointID("repository-fixture:" + tunnelID)
	_, err := f.repository.Create(ctx, CreateRecord{
		OperationID: "op_" + tunnelID, TunnelID: tunnelID,
		StableEndpointID: endpointID, StableEndpoint: "https://" + testutil.EndpointLabel(endpointID) + ".tunnels.example.test",
		AccountID: account, Name: "reuse-name", AccessMode: AccessPublic,
		Origin:         OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"},
		IdempotencyKey: "create:" + tunnelID, RequestHash: hash, ActorID: account, AuditActorID: host,
		ActorType: "host", HostID: host, RequestID: "req_" + tunnelID, CorrelationID: "corr_" + tunnelID,
		SourceMachineID: host, AuditEventID: "aud_" + tunnelID,
	})
	if !errors.Is(err, ErrNameConflict) {
		t.Fatalf("a live tunnel with the same name: err = %v, want ErrNameConflict", err)
	}
}

// An expired tunnel gives its name to a new tunnel or a renamed one, and can still be extended.
func TestExpiredTunnelGivesUpItsNameOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	expire := func(id string) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(context.Background(), `UPDATE paperboat.tunnels SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	patch := func(operation string, record PatchRecord) MutationRecord {
		t.Helper()
		record.OperationID, record.AuditEventID, record.IdempotencyKey = "op_"+operation+f.suffix, "aud_"+operation+f.suffix, operation+f.suffix
		record.RequestHash = sha256.Sum256([]byte(operation))
		record.AccountID, record.ActorID, record.AuditActorID, record.ActorType = account, account, host, "host"
		record.RequestID, record.CorrelationID, record.SourceMachineID = "req_"+operation, "corr_"+operation, host
		record.ExpectedGeneration, record.Now = 1, time.Now().UTC()
		result, err := f.repository.Patch(context.Background(), record)
		if err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
		return result
	}
	first := f.createTunnel(t, account, host, "tun_expired_a_"+f.suffix, "expired-name")
	expire(first.Tunnel.ID)
	second := f.createTunnel(t, account, host, "tun_expired_b_"+f.suffix, "expired-name")
	expire(second.Tunnel.ID)
	third := f.createTunnel(t, account, host, "tun_expired_c_"+f.suffix, "other-name")
	name := "expired-name"
	if got := patch("rename", PatchRecord{TunnelID: third.Tunnel.ID, Name: &name}); got.Tunnel.Name != name {
		t.Fatalf("renamed tunnel = %+v", got.Tunnel)
	}
	until := time.Now().UTC().Add(time.Hour)
	got := patch("extend", PatchRecord{TunnelID: first.Tunnel.ID, ExpiresAt: &until, ExpirySet: true})
	if got.Tunnel.Name != first.Tunnel.ID || got.Tunnel.StableEndpoint != first.Tunnel.StableEndpoint || !got.Tunnel.ExpiresAt.Time.After(time.Now()) {
		t.Fatalf("extended tunnel = %+v", got.Tunnel)
	}
}
