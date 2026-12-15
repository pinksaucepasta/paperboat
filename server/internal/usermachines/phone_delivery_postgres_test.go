package usermachines

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A send to a phone is held on the sender's own machine for exactly that phone; only that phone lists and collects
// it, and every credential binds the delivery session, the holding machine and who may collect.
func TestPhoneDeliveryHeldForTheAccountsOnlinePhonePostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	phone, stale, desktop, matePhone := "phone_rx_"+f.suffix, "phone_stale_"+f.suffix, "desktop_rx_"+f.suffix, "phone_mate_rx_"+f.suffix
	addCLISession(t, f, phone, f.account, "phone")
	addCLISession(t, f, stale, f.account, "phone")
	addCLISession(t, f, desktop, f.account, "desktop")
	addCLISession(t, f, matePhone, mate, "phone")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.phone_deliveries WHERE user_id=ANY($1::text[])`, []string{f.account, mate})
	})
	exec(`UPDATE paperboat.cli_client_sessions SET last_used_at=now() WHERE id=ANY($1::text[])`, []string{phone, matePhone})
	exec(`UPDATE paperboat.cli_client_sessions SET last_used_at=now()-interval '1 hour' WHERE id=$1`, stale)
	exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`, f.machine)
	exec(`UPDATE paperboat.runtime_carrier_attachments SET observed_at=now() WHERE machine_id=$1`, f.machine)

	phones, err := f.service.Phones(ctx, f.account)
	if err != nil || len(phones) != 2 || phones[0].ID != phone || !phones[0].Online || phones[1].ID != stale || phones[1].Online {
		t.Fatalf("phones = %+v, %v; want the online phone first and the stale one offline", phones, err)
	}
	intent := TransferIntent{Mode: "automatic", DeclaredBytes: 10}
	grant, err := f.service.SendToPhone(ctx, f.account, f.machine, phone, desktop, "fb_rx_1", 2, intent)
	if err != nil {
		t.Fatalf("send to phone: %v", err)
	}
	claims, err := signer.VerifyCredential(grant.Descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || claims.MachineID != f.machine || claims.SourceMachineID != f.machine || claims.CLIClientSessionID != desktop || claims.SessionID != grant.DeliveryID || claims.DeliveryClientID != phone || claims.MaxBytes != 10 ||
		grant.Descriptor.SourceMachineID != f.machine || grant.Descriptor.DestinationMachineID != phone {
		t.Fatalf("upload credential lost its exact delivery binding: %v", err)
	}
	if again, err := f.service.SendToPhone(ctx, f.account, f.machine, phone, desktop, "fb_rx_1", 2, intent); err != nil || again.DeliveryID != grant.DeliveryID {
		t.Fatalf("renewal moved the delivery: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET configured_capabilities='{}',observed_capabilities='{}' WHERE id=$1`, source)
	for _, test := range []struct {
		name, account, machine, to, cli string
		want                            error
	}{
		{"offline phone", f.account, f.machine, stale, desktop, ErrPhoneOffline},
		{"another account's phone", f.account, f.machine, matePhone, desktop, ErrNotFound},
		{"a desktop session as phone", f.account, f.machine, desktop, phone, ErrNotFound},
		{"a phone sending to itself", f.account, f.machine, phone, phone, ErrInvalidTransferIntent},
		{"a machine of another account", mate, f.machine, matePhone, desktop, ErrNotFound},
		{"a machine that does not receive files", f.account, source, phone, desktop, ErrMachineCapabilityUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			if g, err := f.service.SendToPhone(ctx, test.account, test.machine, test.to, test.cli, "fb_rx_refused", 1, intent); !errors.Is(err, test.want) || g.Descriptor.Auth.Token != "" {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}

	// A phone never sends to a phone, and a token or recipe session sends only from the machine it is bound to; these
	// sessions are bound to none.
	for name, test := range map[string]struct {
		ctx  context.Context
		cli  string
		want error
	}{
		"another phone of the account":             {ctx, stale, ErrNotFound},
		"an API token session bound to no machine": {auth.WithAPIToken(ctx, "tok_rx_"+f.suffix), desktop, auth.ErrOutsideTokenScope},
		"a recipe session bound to no machine":     {auth.WithRecipe(ctx, "rcp_rx_"+f.suffix, ""), desktop, auth.ErrOutsideReach},
	} {
		t.Run(name, func(t *testing.T) {
			if g, err := f.service.SendToPhone(test.ctx, f.account, f.machine, phone, test.cli, "fb_rx_scope", 1, intent); !errors.Is(err, test.want) || g.Descriptor.Auth.Token != "" {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}

	deliveries, err := f.service.PhoneDeliveries(ctx, f.account, phone)
	if err != nil || len(deliveries) != 1 || deliveries[0].ID != grant.DeliveryID || deliveries[0].MachineID != f.machine || deliveries[0].FileCount != 2 || deliveries[0].TotalBytes != 10 {
		t.Fatalf("deliveries = %+v, %v", deliveries, err)
	}
	for _, other := range []struct{ account, session string }{{f.account, desktop}, {mate, matePhone}, {f.account, stale}} {
		if list, err := f.service.PhoneDeliveries(ctx, other.account, other.session); err == nil && len(list) != 0 || err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s sees another phone's deliveries: %v %v", other.session, list, err)
		}
		if g, err := f.service.CollectPhoneDelivery(ctx, other.account, other.session, grant.DeliveryID); !errors.Is(err, ErrNotFound) || g.Descriptor.Auth.Token != "" {
			t.Fatalf("%s collected another phone's delivery: %v", other.session, err)
		}
	}
	collect, err := f.service.CollectPhoneDelivery(ctx, f.account, phone, grant.DeliveryID)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	pull, err := signer.VerifyCredential(collect.Descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || pull.MachineID != f.machine || pull.SourceMachineID != phone || pull.CLIClientSessionID != phone || pull.SessionID != grant.DeliveryID || pull.DeliveryClientID != "" || pull.TransferDirection != "receive" {
		t.Fatalf("collection credential lost its exact binding: %v", err)
	}
	if err := f.service.FinishPhoneDelivery(ctx, f.account, matePhone, grant.DeliveryID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another phone finished the delivery: %v", err)
	}
	if err := f.service.FinishPhoneDelivery(ctx, f.account, phone, grant.DeliveryID); err != nil {
		t.Fatal(err)
	}
	if list, err := f.service.PhoneDeliveries(ctx, f.account, phone); err != nil || len(list) != 0 {
		t.Fatalf("finished delivery still listed: %v %v", list, err)
	}

	// An expired delivery is dropped when the phone lists.
	expired, err := f.service.SendToPhone(ctx, f.account, f.machine, phone, desktop, "fb_rx_2", 1, intent)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.phone_deliveries SET expires_at=now()-interval '1 minute' WHERE id=$1`, expired.DeliveryID)
	if list, err := f.service.PhoneDeliveries(ctx, f.account, phone); err != nil || len(list) != 0 {
		t.Fatalf("expired delivery listed: %v %v", list, err)
	}
	var left int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.phone_deliveries WHERE id=$1`, expired.DeliveryID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("expired delivery kept: %d %v", left, err)
	}
}

// The per-phone limit holds when sends race: a hold waits for a competing one that took the last place. The account's rows cascade through an index on user_id.
func TestPhoneDeliveryLimitHoldsUnderConcurrentSendsPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	phone := "phone_limit_" + f.suffix
	addCLISession(t, f, phone, f.account, "phone")
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.phone_deliveries WHERE user_id=$1`, f.account)
	})
	now := time.Now().UTC()
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.phone_deliveries(id,user_id,phone_session_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at)
 SELECT 'delivery_fill_'||$4||'_'||n,$1,$2,$3,'fb_fill_'||n,1,1,$5::timestamptz,$5::timestamptz+interval '30 minutes' FROM generate_series(1,$6::int-1) n`, f.account, phone, f.machine, f.suffix, now, maxPhoneDeliveries); err != nil {
		t.Fatal(err)
	}
	// A competing hold has inserted the last free place but not committed yet. The old count-in-INSERT did not see
	// it and inserted a 51st; under the per-phone lock this hold waits for it and is refused.
	competitor, err := f.store.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer competitor.Rollback()
	if _, err := competitor.ExecContext(f.ctx, `SELECT pg_advisory_xact_lock(hashtext('phone_delivery:'||$1))`, phone); err != nil {
		t.Fatal(err)
	}
	if _, err := competitor.ExecContext(f.ctx, `INSERT INTO paperboat.phone_deliveries(id,user_id,phone_session_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at)
 VALUES('delivery_last_'||$4,$1,$2,$3,'fb_last',1,1,$5::timestamptz,$5::timestamptz+interval '30 minutes')`, f.account, phone, f.machine, f.suffix, now); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := f.service.holdPhoneDelivery(f.ctx, f.account, phone, f.machine, "fb_race", 1, 1, now)
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("the hold did not wait for the competing one: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := competitor.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrPhoneDeliveryLimit) {
		t.Fatalf("hold after the last place was taken: %v, want ErrPhoneDeliveryLimit", err)
	}
	var waiting int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.phone_deliveries WHERE phone_session_id=$1`, phone).Scan(&waiting); err != nil || waiting != maxPhoneDeliveries {
		t.Fatalf("%d deliveries wait (%v); want %d", waiting, err, maxPhoneDeliveries)
	}
	var indexed bool
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname='paperboat' AND tablename='phone_deliveries' AND indexdef LIKE '%(user_id)')`).Scan(&indexed); err != nil || !indexed {
		t.Fatalf("phone_deliveries has no user_id index for the users cascade: %v", err)
	}
}
