package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/operationrevocation"
)

// A send to an app is held on the sender's own machine for exactly that app; only that app lists and collects
// it, and every credential binds the delivery session, the holding machine and who may collect.
func TestAppDeliveryHeldForTheAccountsOnlineAppPostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	app, stale, desktop, mateApp := "app_rx_"+f.suffix, "app_stale_"+f.suffix, "desktop_rx_"+f.suffix, "app_mate_rx_"+f.suffix
	addCLISession(t, f, app, f.account, "app")
	addCLISession(t, f, stale, f.account, "app")
	addCLISession(t, f, desktop, f.account, "desktop")
	addCLISession(t, f, mateApp, mate, "app")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.phone_deliveries WHERE user_id=ANY($1::text[])`, []string{f.account, mate})
	})
	exec(`UPDATE paperboat.phones SET seen_at=now() WHERE session_id=ANY($1::text[])`, []string{app, mateApp})
	exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`, f.machine)
	exec(`UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1)`, f.machine)

	apps, _, _, err := f.service.ListInventory(ctx, f.account, InventoryOptions{Limit: 50, Platform: "android"})
	if err != nil || len(apps) != 2 || apps[0].ID != phoneID(app) || apps[0].Platform != "android" || !apps[0].Online || apps[1].ID != phoneID(stale) || apps[1].Online {
		t.Fatalf("apps = %+v, %v; want the online app first and the stale one offline", apps, err)
	}
	intent := TransferIntent{Mode: "automatic", DeclaredBytes: 10}
	grant, err := f.service.SendToApp(ctx, f.account, f.machine, phoneID(app), desktop, "fb_rx_1", 2, intent)
	if err != nil {
		t.Fatalf("send to app: %v", err)
	}
	claims, err := signer.VerifyCredential(grant.Descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || claims.MachineID != f.machine || claims.SourceMachineID != f.machine || claims.CLIClientSessionID != desktop || claims.SessionID != grant.DeliveryID || claims.DeliveryClientID != phoneID(app) || claims.MaxBytes != 10 ||
		grant.Descriptor.SourceMachineID != f.machine || grant.Descriptor.DestinationMachineID != phoneID(app) {
		t.Fatalf("upload credential lost its exact delivery binding: %v", err)
	}
	if again, err := f.service.SendToApp(ctx, f.account, f.machine, phoneID(app), desktop, "fb_rx_1", 2, intent); err != nil || again.DeliveryID != grant.DeliveryID {
		t.Fatalf("renewal moved the delivery: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET configured_capabilities='{}',observed_capabilities='{}' WHERE id=$1`, source)
	for _, test := range []struct {
		name, account, machine, to, cli string
		want                            error
	}{
		{"another account's app", f.account, f.machine, phoneID(mateApp), desktop, ErrNotFound},
		{"an app's session id", f.account, f.machine, app, desktop, ErrNotFound},
		{"a desktop session as app", f.account, f.machine, desktop, app, ErrNotFound},
		{"an app sending to itself", f.account, f.machine, phoneID(app), app, ErrInvalidTransferIntent},
		{"a machine of another account", mate, f.machine, phoneID(mateApp), desktop, ErrNotFound},
		{"a machine that does not receive files", f.account, source, phoneID(app), desktop, ErrMachineCapabilityUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			if g, err := f.service.SendToApp(ctx, test.account, test.machine, test.to, test.cli, "fb_rx_refused", 1, intent); !errors.Is(err, test.want) || g.Descriptor.Auth.Token != "" {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}

	// A token or recipe session sends only from the machine it is bound to; these sessions are bound to none.
	for name, test := range map[string]struct {
		ctx  context.Context
		cli  string
		want error
	}{
		"an API token session bound to no machine": {auth.WithAPIToken(ctx, "tok_rx_"+f.suffix), desktop, auth.ErrOutsideTokenScope},
		"a recipe session bound to no machine":     {auth.WithRecipe(ctx, "rcp_rx_"+f.suffix, ""), desktop, auth.ErrOutsideReach},
	} {
		t.Run(name, func(t *testing.T) {
			if g, err := f.service.SendToApp(test.ctx, f.account, f.machine, phoneID(app), test.cli, "fb_rx_scope", 1, intent); !errors.Is(err, test.want) || g.Descriptor.Auth.Token != "" {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}

	// A closed app is sent files too: they wait. What waits shows on the app, and what the app says it runs on.
	waiting, err := f.service.SendToApp(ctx, f.account, f.machine, phoneID(stale), desktop, "fb_rx_closed", 3, intent)
	if err != nil {
		t.Fatalf("send to a closed app: %v", err)
	}
	if err := f.service.SetPhoneDevice(ctx, f.account, stale, phoneID(stale), PhoneDevice{Model: " Google Pixel 6a ", OSVersion: "16"}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.service.Phone(ctx, f.account, phoneID(stale)); err != nil || got.Phone.WaitingFiles != 3 || got.Phone.WaitingBytes != 10 || len(got.Phone.WaitingOn) != 1 || got.Phone.Model != "Google Pixel 6a" || got.Phone.OSVersion != "16" || got.Phone.AppVersion != "" || got.Phone.SignedInAt.IsZero() {
		t.Fatalf("the closed app = %+v, %v", got, err)
	}
	if err := f.service.SetPhoneDevice(ctx, f.account, desktop, phoneID(stale), PhoneDevice{Model: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a desktop session reported a device: %v", err)
	}
	if err := f.service.SetPhoneDevice(ctx, f.account, stale, phoneID(stale), PhoneDevice{Model: "a\nb"}); !errors.Is(err, ErrInvalidPhoneDevice) {
		t.Fatalf("a line break in a model: %v", err)
	}
	for _, bad := range []string{"https://push.example.test/x", "https://fcm.googleapis.com/fcm/send/a?b", "https://fcm.googleapis.com/fcm/send/" + strings.Repeat("a", 901)} {
		if err := f.service.SetPhoneDevice(ctx, f.account, stale, phoneID(stale), PhoneDevice{PushAddress: bad}); !errors.Is(err, ErrInvalidPhoneDevice) {
			t.Fatalf("push address %.60s: %v", bad, err)
		}
	}
	// It tells its push address once; a later report without one keeps it.
	const address = "https://fcm.googleapis.com/fcm/send/phone:1_a-b"
	for _, reported := range []string{address, ""} {
		if err := f.service.SetPhoneDevice(ctx, f.account, stale, phoneID(stale), PhoneDevice{Model: "Google Pixel 6a", PushAddress: reported}); err != nil {
			t.Fatal(err)
		}
	}
	woken := make(chan string, 2)
	f.service.ConfigurePhoneWaker(func(_ context.Context, phone, at string) (bool, error) {
		woken <- phone + " " + at
		return true, nil
	})
	// Until the machine has every file a delivery lasts minutes; then as long as the machine keeps them.
	lasts := func() time.Duration {
		list, err := f.service.AppDeliveries(ctx, f.account, stale)
		if err != nil || len(list) != 1 {
			t.Fatalf("waiting = %+v, %v", list, err)
		}
		return time.Until(list[0].ExpiresAt)
	}
	if left := lasts(); left > appDeliveryLifetime+time.Minute {
		t.Fatalf("an unfinished upload lasts %v", left)
	}
	f.service.fileTransferPolicy.RetentionSeconds = 604800
	if err := f.service.KeepAppDelivery(ctx, f.account, phoneID(app), waiting.DeliveryID); err != nil || lasts() > appDeliveryLifetime+time.Minute {
		t.Fatalf("another app's name kept the delivery: %v", err)
	}
	if err := f.service.KeepAppDelivery(ctx, f.account, phoneID(stale), waiting.DeliveryID); err != nil || lasts() < 167*time.Hour {
		t.Fatalf("a finished upload: %v", err)
	}
	if err := f.service.KeepAppDelivery(ctx, f.account, phoneID(stale), waiting.DeliveryID); err != nil {
		t.Fatal(err)
	}
	// The whole upload wakes the phone once, another app's name did not, and an address that is gone is forgotten.
	if got := <-woken; got != phoneID(stale)+" "+address || len(woken) != 0 {
		t.Fatalf("woke %q", got)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var kept sql.NullString
		if err := f.service.db.SQL().QueryRowContext(ctx, `SELECT push_address FROM phones WHERE id=$1`, phoneID(stale)).Scan(&kept); err != nil {
			t.Fatal(err)
		}
		if !kept.Valid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("an address that is gone was kept")
		}
	}
	// The machine that keeps the files may be asked for their names, by the phone's owner only.
	exec(`UPDATE paperboat.user_machines SET state='online',online=true WHERE id=$1`, f.machine)
	if grants, err := f.service.FileListGrants(ctx, f.account, []string{waiting.DeliveryID}); err != nil || len(grants) != 1 || grants[0].MachineID != f.machine || len(grants[0].Lists) != 1 || grants[0].Lists[0].RequestID != waiting.DeliveryID || grants[0].Lists[0].PhoneID != phoneID(stale) {
		t.Fatalf("grants for the names = %+v, %v", grants, err)
	}
	if grants, err := f.service.FileListGrants(ctx, "acct_other", []string{waiting.DeliveryID}); err != nil || len(grants) != 0 {
		t.Fatalf("another account may ask for the names: %+v, %v", grants, err)
	}
	if got, err := f.service.Phone(ctx, f.account, phoneID(stale)); err != nil || len(got.Phone.Waiting) != 1 || got.Phone.Waiting[0].ID != waiting.DeliveryID || got.Phone.Waiting[0].FileCount != 3 || got.Phone.Waiting[0].ExpiresAt.IsZero() {
		t.Fatalf("what waits = %+v, %v", got.Phone, err)
	}
	// What its sender reads: the machine is on and the phone was just woken; a minute later it is overdue, until the
	// phone, heard from again, is taking the files.
	overdue := func() bool {
		t.Helper()
		got, err := f.service.Phone(ctx, f.account, phoneID(stale))
		if err != nil || len(got.Phone.Waiting) != 1 || !got.Phone.Waiting[0].MachineOnline {
			t.Fatalf("what waits = %+v, %v", got.Phone, err)
		}
		return got.Phone.Waiting[0].Overdue
	}
	if overdue() {
		t.Fatal("a phone just woken is overdue")
	}
	exec(`UPDATE paperboat.phone_deliveries SET kept_at=now()-interval '2 minutes' WHERE id=$1`, waiting.DeliveryID)
	if !overdue() {
		t.Fatal("a phone that has not collected for two minutes is not overdue")
	}
	if _, err := f.service.CollectAppDelivery(ctx, f.account, stale, waiting.DeliveryID); err != nil || !overdue() {
		t.Fatalf("a silent phone that once began is not overdue: %v", err)
	}
	exec(`UPDATE paperboat.phones SET seen_at=now() WHERE session_id=$1`, stale)
	if overdue() {
		t.Fatal("a phone collecting the files is overdue")
	}
	// Cancel is its owner's, and names the phone.
	for _, other := range [][2]string{{"acct_other", phoneID(stale)}, {f.account, phoneID(app)}} {
		if err := f.service.CancelAppDelivery(ctx, other[0], other[1], waiting.DeliveryID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%v canceled: %v", other, err)
		}
	}
	if err := f.service.CancelAppDelivery(ctx, f.account, phoneID(stale), waiting.DeliveryID); err != nil {
		t.Fatal(err)
	}

	deliveries, err := f.service.AppDeliveries(ctx, f.account, app)
	if err != nil || len(deliveries) != 1 || deliveries[0].ID != grant.DeliveryID || deliveries[0].MachineID != f.machine || deliveries[0].FileCount != 2 || deliveries[0].TotalBytes != 10 {
		t.Fatalf("deliveries = %+v, %v", deliveries, err)
	}
	for _, other := range []struct{ account, session string }{{f.account, desktop}, {mate, mateApp}, {f.account, stale}} {
		if list, err := f.service.AppDeliveries(ctx, other.account, other.session); err == nil && len(list) != 0 || err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s sees another app's deliveries: %v %v", other.session, list, err)
		}
		if g, err := f.service.CollectAppDelivery(ctx, other.account, other.session, grant.DeliveryID); !errors.Is(err, ErrNotFound) || g.Descriptor.Auth.Token != "" {
			t.Fatalf("%s collected another app's delivery: %v", other.session, err)
		}
	}
	collect, err := f.service.CollectAppDelivery(ctx, f.account, app, grant.DeliveryID)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	pull, err := signer.VerifyCredential(collect.Descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || pull.MachineID != f.machine || pull.SourceMachineID != phoneID(app) || pull.CLIClientSessionID != app || pull.SessionID != grant.DeliveryID || pull.DeliveryClientID != phoneID(app) || pull.TransferDirection != "receive" {
		t.Fatalf("collection credential lost its exact binding: %v", err)
	}
	if err := f.service.FinishAppDelivery(ctx, f.account, phoneID(mateApp), grant.DeliveryID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another app finished the delivery: %v", err)
	}
	if err := f.service.FinishAppDelivery(ctx, f.account, phoneID(app), grant.DeliveryID); err != nil {
		t.Fatal(err)
	}
	if list, err := f.service.AppDeliveries(ctx, f.account, app); err != nil || len(list) != 0 {
		t.Fatalf("finished delivery still listed: %v %v", list, err)
	}

	// An expired delivery is dropped when the app lists.
	expired, err := f.service.SendToApp(ctx, f.account, f.machine, phoneID(app), desktop, "fb_rx_2", 1, intent)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.phone_deliveries SET expires_at=now()-interval '1 minute' WHERE id=$1`, expired.DeliveryID)
	if list, err := f.service.AppDeliveries(ctx, f.account, app); err != nil || len(list) != 0 {
		t.Fatalf("expired delivery listed: %v %v", list, err)
	}
	var left int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.phone_deliveries WHERE id=$1`, expired.DeliveryID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("expired delivery kept: %d %v", left, err)
	}
	checkFileEvent := func(event, deliveryID, appID string, wantFiles int64) {
		t.Helper()
		rows, err := f.store.SQL().QueryContext(f.ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,resource_id,coalesce(metadata->>'machine_id',''),coalesce(metadata->>'count','0'),coalesce(targets::text,'[]')
 FROM paperboat.audit_events WHERE event_type=$1 AND idempotency_key=$2`, event, event+":"+deliveryID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var actorType, actorID, result, resourceType, resourceID, machineID, rawFiles, rawTargets string
			if err := rows.Scan(&actorType, &actorID, &result, &resourceType, &resourceID, &machineID, &rawFiles, &rawTargets); err != nil {
				t.Fatal(err)
			}
			var files int64
			if err := json.Unmarshal([]byte(rawFiles), &files); err != nil {
				t.Fatal(err)
			}
			var targets []audit.Target
			if err := json.Unmarshal([]byte(rawTargets), &targets); err != nil {
				t.Fatal(err)
			}
			// Compare Type and ID only: the DB trigger fills the source machine's Name with its alias.
			for i := range targets {
				targets[i].Name = ""
			}
			if actorType != "user" || actorID != f.account || result != "success" || resourceType != "personal_inbox" || resourceID != f.account || machineID != f.machine || files != wantFiles || !slices.Equal(targets, []audit.Target{{Type: "machine", ID: appID}, {Type: "machine", ID: f.machine}}) {
				t.Fatalf("%s row = actor_type=%q actor_user_id=%q result=%q resource=%s/%s machine=%q count=%d targets=%+v", event, actorType, actorID, result, resourceType, resourceID, machineID, files, targets)
			}
			count++
		}
		if rows.Err() != nil || count != 1 {
			t.Fatalf("%s count for %s = %d, want 1 (%v)", event, deliveryID, count, rows.Err())
		}
	}
	checkFileEvent("file.requested", waiting.DeliveryID, phoneID(stale), 3)
	checkFileEvent("file.canceled", waiting.DeliveryID, phoneID(stale), 3)
	var waitingReceived int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='file.received' AND idempotency_key=$1`, "file.received:"+waiting.DeliveryID).Scan(&waitingReceived); err != nil || waitingReceived != 0 {
		t.Fatalf("canceled delivery wrote %d file.received rows (%v)", waitingReceived, err)
	}
	checkFileEvent("file.received", grant.DeliveryID, phoneID(app), 2)
}

// One phone of the account sends to another: the upload goes to a machine the account owns, as the sending phone's own
// endpoint, and only the named phone collects it. Another account, a teammate, a signed-out phone on either side, the
// phone itself and any machine the account does not own are refused, on a renewal as on the first call.
func TestAppSendsToAnotherAppOfTheSameAccountPostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	stranger := "ws_stranger_" + f.suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, stranger)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, stranger)
	})
	from, to, mateApp, strangerApp := "app_p2p_from_"+f.suffix, "app_p2p_to_"+f.suffix, "app_p2p_mate_"+f.suffix, "app_p2p_other_"+f.suffix
	addCLISession(t, f, from, f.account, "app")
	addCLISession(t, f, to, f.account, "app")
	addCLISession(t, f, mateApp, mate, "app")
	addCLISession(t, f, strangerApp, stranger, "app")
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.phone_deliveries WHERE user_id=ANY($1::text[])`, []string{f.account, mate, stranger})
	})
	exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`, f.machine)
	exec(`UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1)`, f.machine)

	intent := TransferIntent{Mode: "automatic", DeclaredBytes: 10}
	send := func(account, machine, to, from string) (AppDeliveryGrant, error) {
		return f.service.SendToApp(ctx, account, machine, phoneID(to), from, "fb_p2p", 1, intent)
	}
	refused := func(name string, want error, account, machine, to, from string) {
		t.Helper()
		if g, err := send(account, machine, to, from); !errors.Is(err, want) || g.Descriptor.Auth.Token != "" {
			t.Errorf("%s: got %v, want %v", name, err, want)
		}
	}
	grant, err := send(f.account, f.machine, to, from)
	if err != nil {
		t.Fatalf("a phone to another phone of its account: %v", err)
	}
	claims, err := signer.VerifyCredential(grant.Descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || claims.MachineID != f.machine || claims.SourceMachineID != phoneID(from) || claims.CLIClientSessionID != from || claims.UserID != f.account ||
		claims.SessionID != grant.DeliveryID || claims.DeliveryClientID != phoneID(to) || claims.MaxBytes != 10 || claims.TransferDirection == "receive" ||
		grant.Descriptor.SourceMachineID != phoneID(from) || grant.Descriptor.DestinationMachineID != phoneID(to) {
		t.Fatalf("upload credential lost its exact binding: %+v, %v", claims, err)
	}
	if list, err := f.service.AppDeliveries(ctx, f.account, to); err != nil || len(list) != 1 || list[0].ID != grant.DeliveryID || list[0].MachineID != f.machine {
		t.Fatalf("the receiving phone sees %+v, %v", list, err)
	}
	if g, err := f.service.CollectAppDelivery(ctx, f.account, from, grant.DeliveryID); !errors.Is(err, ErrNotFound) || g.Descriptor.Auth.Token != "" {
		t.Fatalf("the sending phone collected it: %v", err)
	}
	if g, err := f.service.CollectAppDelivery(ctx, f.account, to, grant.DeliveryID); err != nil || g.Descriptor.Auth.Token == "" {
		t.Fatalf("collect: %v", err)
	}

	refused("itself", ErrInvalidTransferIntent, f.account, f.machine, from, from)
	refused("another account's phone", ErrNotFound, f.account, f.machine, strangerApp, from)
	refused("a teammate's phone", ErrNotFound, f.account, f.machine, mateApp, from)
	refused("from a teammate's phone", ErrNotFound, mate, f.machine, to, mateApp)
	refused("a teammate's phone naming this account", ErrNotFound, f.account, f.machine, to, mateApp)
	refused("a teammate between own phones over a machine of this account", ErrNotFound, mate, f.machine, mateApp, from)

	// A team's machine never holds it, even one the account may send files to.
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, source, f.teamOne)
	refused("over a team's machine", ErrNotFound, f.account, source, to, from)

	// Signed out on either side: the next credential, a renewal included, is refused.
	revoke := func(id, state string, revoked bool) {
		exec(`UPDATE paperboat.cli_client_sessions SET state=$2,revoked_at=CASE WHEN $3 THEN now() END WHERE id=$1`, id, state, revoked)
	}
	revoke(to, "revoked", true)
	refused("a signed-out receiving phone", ErrNotFound, f.account, f.machine, to, from)
	if g, err := f.service.CollectAppDelivery(ctx, f.account, to, grant.DeliveryID); !errors.Is(err, ErrNotFound) || g.Descriptor.Auth.Token != "" {
		t.Fatalf("a signed-out phone collected: %v", err)
	}
	revoke(to, "active", false)
	revoke(from, "revoked", true)
	refused("a signed-out sending phone", ErrNotFound, f.account, f.machine, to, from)
	revoke(from, "active", false)
	if again, err := send(f.account, f.machine, to, from); err != nil || again.DeliveryID != grant.DeliveryID {
		t.Fatalf("renewal moved the delivery: %v", err)
	}
}

// The per-app limit holds when sends race: a hold waits for a competing one that took the last place. The account's rows cascade through an index on user_id.
func TestAppDeliveryLimitHoldsUnderConcurrentSendsPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	app := phoneID("app_limit_" + f.suffix)
	addCLISession(t, f, "app_limit_"+f.suffix, f.account, "app")
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.phone_deliveries WHERE user_id=$1`, f.account)
	})
	now := time.Now().UTC()
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.phone_deliveries(id,user_id,phone_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at)
 SELECT 'delivery_fill_'||$4||'_'||n,$1,$2,$3,'fb_fill_'||n,1,1,$5::timestamptz,$5::timestamptz+interval '30 minutes' FROM generate_series(1,$6::int-1) n`, f.account, app, f.machine, f.suffix, now, maxAppDeliveries); err != nil {
		t.Fatal(err)
	}
	// A competing hold has inserted the last free place but not committed yet. The old count-in-INSERT did not see
	// it and inserted a 51st; under the per-app lock this hold waits for it and is refused.
	competitor, err := f.store.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer competitor.Rollback()
	if _, err := competitor.ExecContext(f.ctx, `SELECT pg_advisory_xact_lock(hashtext('app_delivery:'||$1))`, app); err != nil {
		t.Fatal(err)
	}
	if _, err := competitor.ExecContext(f.ctx, `INSERT INTO paperboat.phone_deliveries(id,user_id,phone_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at)
 VALUES('delivery_last_'||$4,$1,$2,$3,'fb_last',1,1,$5::timestamptz,$5::timestamptz+interval '30 minutes')`, f.account, app, f.machine, f.suffix, now); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := f.service.holdAppDelivery(f.ctx, f.account, app, f.machine, "fb_race", 1, 1, now)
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
	if err := <-result; !errors.Is(err, ErrAppDeliveryLimit) {
		t.Fatalf("hold after the last place was taken: %v, want ErrAppDeliveryLimit", err)
	}
	var waiting int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.phone_deliveries WHERE phone_id=$1`, app).Scan(&waiting); err != nil || waiting != maxAppDeliveries {
		t.Fatalf("%d deliveries wait (%v); want %d", waiting, err, maxAppDeliveries)
	}
	// An Inbox send takes its place before the machine copies the file: refused here, nothing was copied.
	if id, _, err := f.service.PrepareInboxAppDelivery(f.ctx, f.account, app, f.machine, ""); !errors.Is(err, ErrAppDeliveryLimit) || id != "" {
		t.Fatalf("an Inbox send past the limit was given %q, %v", id, err)
	}
	if err := f.service.FinishAppDelivery(f.ctx, f.account, app, "delivery_last_"+f.suffix); err != nil {
		t.Fatal(err)
	}
	f.service.fileTransferPolicy.RetentionSeconds = 604800
	f.service.fileTransferPolicy.AutomaticMaxBatchBytes = 2000
	id, maxBytes, err := f.service.PrepareInboxAppDelivery(f.ctx, f.account, app, f.machine, "")
	if err != nil || maxBytes != 2000 {
		t.Fatalf("an Inbox send up to %d bytes, %v; want the policy's Automatic bound", maxBytes, err)
	}
	// Asked about again while the machine copies: the same place. An id that is no send of this app is none.
	if again, _, err := f.service.PrepareInboxAppDelivery(f.ctx, f.account, app, f.machine, id); err != nil || again != id {
		t.Fatalf("asked again: %q, %v, want %q", again, err, id)
	}
	if _, _, err := f.service.PrepareInboxAppDelivery(f.ctx, f.account, app, f.machine, "delivery_made_up"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a made-up delivery: %v", err)
	}
	// While the machine copies, the phone neither sees nor collects it: it has no size yet.
	listed := func() bool {
		t.Helper()
		list, err := f.service.AppDeliveries(f.ctx, f.account, "app_limit_"+f.suffix)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list, func(d AppDelivery) bool { return d.ID == id })
	}
	if _, err := f.service.CollectAppDelivery(f.ctx, f.account, "app_limit_"+f.suffix, id); !errors.Is(err, ErrNotFound) || listed() {
		t.Fatalf("a send whose file is still being copied was collected: %v", err)
	}
	if err := f.service.RecordInboxAppDelivery(f.ctx, f.account, app, id, 42); err != nil {
		t.Fatal(err)
	}
	if !listed() {
		t.Fatal("a copied file is not listed for its phone")
	}
	var size int64
	var lasts float64
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT total_bytes,extract(epoch FROM expires_at-now()) FROM paperboat.phone_deliveries WHERE id=$1`, id).Scan(&size, &lasts); err != nil || size != 42 || lasts < 600000 {
		t.Fatalf("the recorded send: %d bytes for %v s, %v", size, lasts, err)
	}
	// A copy that fails after the phone asked for it was no send: nothing says it was received.
	if err := f.service.FinishAppDelivery(f.ctx, f.account, app, id); err != nil {
		t.Fatal(err)
	}
	if id, _, err = f.service.PrepareInboxAppDelivery(f.ctx, f.account, app, f.machine, ""); err != nil {
		t.Fatal(err)
	}
	_, _ = f.service.CollectAppDelivery(f.ctx, f.account, "app_limit_"+f.suffix, id)
	if err := f.service.FinishAppDelivery(f.ctx, f.account, app, id); err != nil {
		t.Fatal(err)
	}
	var told int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE idempotency_key LIKE '%:'||$1`, id).Scan(&told); err != nil || told != 0 {
		t.Fatalf("a failed copy wrote %d file events (%v), want none", told, err)
	}
	var indexed bool
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname='paperboat' AND tablename='phone_deliveries' AND indexdef LIKE '%(user_id)')`).Scan(&indexed); err != nil || !indexed {
		t.Fatalf("phone_deliveries has no user_id index for the users cascade: %v", err)
	}
}

// The app's native stream for a machine's Inbox is a collection credential for a session no files are held for, and
// only for a machine whose Inbox the account manages, from an app session.
func TestInboxStreamGrantsOnlyAManagedMachinesCollectionPostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	app, desktop, mateApp := "app_ix_"+f.suffix, "desktop_ix_"+f.suffix, "app_mate_ix_"+f.suffix
	addCLISession(t, f, app, f.account, "app")
	addCLISession(t, f, desktop, f.account, "desktop")
	addCLISession(t, f, mateApp, mate, "app")
	for _, query := range []string{
		`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`,
		`UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1)`,
	} {
		if _, err := f.store.SQL().ExecContext(f.ctx, query, f.machine); err != nil {
			t.Fatal(err)
		}
	}
	grant, err := f.service.InboxStream(ctx, f.account, app, f.machine)
	if err != nil {
		t.Fatalf("inbox stream: %v", err)
	}
	claims, err := signer.VerifyCredential(grant.Descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || claims.MachineID != f.machine || claims.SourceMachineID != phoneID(app) || claims.CLIClientSessionID != app || claims.TransferDirection != "receive" ||
		!strings.HasPrefix(claims.SessionID, "inbox_") || claims.SessionID != grant.DeliveryID || claims.DeliveryClientID != phoneID(app) {
		t.Fatalf("stream credential lost its binding: %+v %v", claims, err)
	}
	if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.user_machines SET configured_capabilities='{}',observed_capabilities='{}' WHERE id=$1`, source); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, account, session, machine string
		want                            error
	}{
		{"another account's machine", mate, mateApp, f.machine, ErrNotFound},
		{"a desktop session", f.account, desktop, f.machine, ErrNotFound},
		{"another account's app", f.account, mateApp, f.machine, ErrNotFound},
		{"a machine that does not receive files", f.account, app, source, ErrMachineCapabilityUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			if g, err := f.service.InboxStream(ctx, test.account, test.session, test.machine); !errors.Is(err, test.want) || g.Descriptor.Auth.Token != "" {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
}

// The console holds a delivery for an app under its own terminal session: the delivery takes that session's id,
// and only the account's own open session, on a machine that receives files, for the account's own open app is
// accepted. The app lists and collects it like any other delivery, with that id as its session.
func TestBrowserAppDeliveryHeldUnderOwnTerminalSessionPostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	app, stale, mateApp := "app_bd_"+f.suffix, "app_bd_stale_"+f.suffix, "app_bd_mate_"+f.suffix
	addCLISession(t, f, app, f.account, "app")
	addCLISession(t, f, stale, f.account, "app")
	addCLISession(t, f, mateApp, mate, "app")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	sessions := map[string]string{"own": "term_bd_own_" + f.suffix, "closed": "term_bd_closed_" + f.suffix, "exited": "term_bd_exited_" + f.suffix, "mate": "term_bd_mate_" + f.suffix, "nofiles": "term_bd_nofiles_" + f.suffix}
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.phone_deliveries WHERE user_id=ANY($1::text[])`, []string{f.account, mate})
		for _, id := range sessions {
			_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, id)
		}
	})
	exec(`UPDATE paperboat.phones SET seen_at=now() WHERE session_id=ANY($1::text[])`, []string{app, mateApp})
	exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`, f.machine)
	exec(`UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1)`, f.machine)
	for name, owner := range map[string]string{"own": f.account, "closed": f.account, "exited": f.account, "mate": mate} {
		exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,idempotency_key) VALUES($1,$2,$3,$4,$1)`, sessions[name], f.machine, owner, name)
	}
	exec(`UPDATE paperboat.user_machine_terminal_sessions SET desired_state='closed' WHERE id=$1`, sessions["closed"])
	exec(`UPDATE paperboat.user_machine_terminal_sessions SET runtime_state='exited' WHERE id=$1`, sessions["exited"])
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,idempotency_key) VALUES($1,$2,$3,'nofiles',$1)`, sessions["nofiles"], source, f.account)

	apps, _, _, err := f.service.ListInventory(ctx, f.account, InventoryOptions{Limit: 50, Platform: "android"})
	only := MachineCapabilities{FileReceive: CapabilityAvailability{Configured: true, Observed: true}}
	if err != nil || len(apps) != 2 || apps[0].Capabilities != only {
		t.Fatalf("apps = %+v, %v; want each phone listed as able to receive files and nothing else", apps, err)
	}
	intent := TransferIntent{Mode: "automatic", DeclaredBytes: 10}
	held, err := f.service.HoldBrowserAppDelivery(ctx, f.account, phoneID(app), sessions["own"], 2, intent)
	if err != nil || held.DeliveryID != sessions["own"] || held.MachineID != f.machine {
		t.Fatalf("hold = %+v, %v; want the delivery under the terminal session's id on its machine", held, err)
	}
	if again, err := f.service.HoldBrowserAppDelivery(ctx, f.account, phoneID(app), sessions["own"], 2, intent); err != nil || again != held {
		t.Fatalf("a second call moved the delivery: %+v %v", again, err)
	}
	deliveries, err := f.service.AppDeliveries(ctx, f.account, app)
	if err != nil || len(deliveries) != 1 || deliveries[0].ID != sessions["own"] || deliveries[0].MachineID != f.machine || deliveries[0].FileCount != 2 || deliveries[0].TotalBytes != 10 {
		t.Fatalf("deliveries = %+v, %v", deliveries, err)
	}
	collect, err := f.service.CollectAppDelivery(ctx, f.account, app, held.DeliveryID)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	pull, err := signer.VerifyCredential(collect.Descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || pull.MachineID != f.machine || pull.CLIClientSessionID != app || pull.SessionID != sessions["own"] || pull.TransferDirection != "receive" {
		t.Fatalf("the app's collection is not bound to the terminal session's id: %v", err)
	}

	// One app per terminal session: a second app is refused while the first holds it, and takes the id once that
	// delivery has expired.
	other := "app_bd_other_" + f.suffix
	addCLISession(t, f, other, f.account, "app")
	exec(`UPDATE paperboat.phones SET seen_at=now() WHERE session_id=$1`, other)
	if _, err := f.service.HoldBrowserAppDelivery(ctx, f.account, phoneID(other), sessions["own"], 1, intent); !errors.Is(err, ErrAppDeliveryTaken) {
		t.Fatalf("a second app took the session's delivery: %v", err)
	}
	exec(`UPDATE paperboat.phone_deliveries SET expires_at=now()-interval '1 minute' WHERE id=$1`, sessions["own"])
	if got, err := f.service.HoldBrowserAppDelivery(ctx, f.account, phoneID(other), sessions["own"], 1, intent); err != nil || got.DeliveryID != sessions["own"] {
		t.Fatalf("an expired delivery kept the session: %+v %v", got, err)
	}
	if list, err := f.service.AppDeliveries(ctx, f.account, app); err != nil || len(list) != 0 {
		t.Fatalf("the first app still lists the session's delivery: %v %v", list, err)
	}
	if g, err := f.service.CollectAppDelivery(ctx, f.account, app, sessions["own"]); !errors.Is(err, ErrNotFound) || g.Descriptor.Auth.Token != "" {
		t.Fatalf("the first app collected the other app's delivery: %v", err)
	}

	exec(`UPDATE paperboat.user_machines SET configured_capabilities='{}',observed_capabilities='{}' WHERE id=$1`, source)
	for _, test := range []struct {
		name, account, app, session string
		files                       int
		intent                      TransferIntent
		want                        error
	}{
		{"another account's app", f.account, mateApp, sessions["own"], 1, intent, ErrNotFound},
		{"another account's terminal session", f.account, app, sessions["mate"], 1, intent, ErrNotFound},
		{"a terminal session of the account's that is closed", f.account, app, sessions["closed"], 1, intent, ErrNotFound},
		{"a terminal session whose shell has exited", f.account, app, sessions["exited"], 1, intent, ErrNotFound},
		{"a terminal session that does not exist", f.account, app, "term_missing", 1, intent, ErrNotFound},
		{"a machine that does not receive files", f.account, app, sessions["nofiles"], 1, intent, ErrMachineCapabilityUnavailable},
		{"no files", f.account, app, sessions["own"], 0, intent, ErrInvalidTransferIntent},
		{"no bytes", f.account, app, sessions["own"], 1, TransferIntent{Mode: "automatic"}, ErrInvalidTransferIntent},
		{"a delivery's direction", f.account, app, sessions["own"], 1, TransferIntent{Mode: "automatic", DeclaredBytes: 1, Direction: "receive"}, ErrInvalidTransferIntent},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, err := f.service.HoldBrowserAppDelivery(ctx, test.account, phoneID(test.app), test.session, test.files, test.intent); !errors.Is(err, test.want) || got.DeliveryID != "" {
				t.Fatalf("got %+v, %v; want %v", got, err, test.want)
			}
		})
	}
	var tooLarge *TransferTooLargeError
	over := TransferIntent{Mode: "automatic", DeclaredBytes: f.service.fileTransferPolicy.AutomaticMaxBatchBytes + 1}
	if _, err := f.service.HoldBrowserAppDelivery(ctx, f.account, phoneID(app), sessions["own"], 1, over); !errors.As(err, &tooLarge) {
		t.Fatalf("an automatic send over the bound: %v", err)
	}
}

// Whoever loses files access to a machine no longer sees its name, or that anything waits on it, and their deliveries go.
func TestAppDeliveriesEndWithAccessToTheirMachinePostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	mate := addTeammate(t, f)
	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal", "files")
	session := "app_leaver_" + f.suffix
	app := phoneID(session)
	addCLISession(t, f, session, mate, "app")
	now := time.Now().UTC()
	if _, err := f.service.holdAppDelivery(f.ctx, mate, app, f.machine, "fb_leaver", 2, 10, now); err != nil {
		t.Fatal(err)
	}
	if got, err := f.service.Phone(f.ctx, mate, app); err != nil || got.Phone.WaitingFiles != 2 || len(got.Phone.WaitingOn) != 1 {
		t.Fatalf("a member's app = %+v, %v", got, err)
	}
	if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.teamOne, mate); err != nil {
		t.Fatal(err)
	}
	if got, err := f.service.Phone(f.ctx, mate, app); err != nil || got.Phone.WaitingFiles != 0 || got.Phone.WaitingBytes != 0 || len(got.Phone.WaitingOn) != 0 {
		t.Errorf("after the access ended the app still shows %+v, %v", got, err)
	}
	if list, err := f.service.AppDeliveries(f.ctx, mate, session); err != nil || len(list) != 0 {
		t.Errorf("after the access ended the app lists %+v, %v", list, err)
	}
	var left int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.phone_deliveries WHERE phone_id=$1`, app).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d deliveries are left, %v", left, err)
	}
}

// A machine that names what it holds for apps hears which of it nobody can collect: a phone removed from
// the account, a person who lost the machine, and a copy whose send was never recorded. What still waits, also for a
// signed-out phone, and what is not a phone's, stays.
func TestMachineHearsWhichHeldDeliveriesEndedPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	mate := addTeammate(t, f)
	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal", "files")
	app, removed, leaver, desktop := "app_keep_"+f.suffix, "app_gone_"+f.suffix, "app_left_"+f.suffix, "desktop_held_"+f.suffix
	addCLISession(t, f, app, f.account, "app")
	addCLISession(t, f, removed, f.account, "app")
	addCLISession(t, f, leaver, mate, "app")
	addCLISession(t, f, desktop, f.account, "desktop")
	hold := func(account, session string) operationrevocation.HeldDelivery {
		t.Helper()
		app := phoneID(session)
		id, err := f.service.holdAppDelivery(f.ctx, account, app, f.machine, "fb_"+app, 1, 1, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		return operationrevocation.HeldDelivery{AppID: app, DeliveryID: id}
	}
	kept, gone, left := hold(f.account, app), hold(f.account, removed), hold(mate, leaver)
	unrecorded := operationrevocation.HeldDelivery{AppID: phoneID(app), DeliveryID: "delivery_unrecorded"}
	held := []operationrevocation.HeldDelivery{kept, gone, left, unrecorded, {AppID: desktop, DeliveryID: "ses_terminal"}, {AppID: "app_unknown", DeliveryID: "delivery_unknown"}}
	edge := controlplane.NewEdgeService(f.store, "")
	ask := func(environment string) []string {
		t.Helper()
		ended, err := edge.UncollectableDeliveries(f.ctx, environment, held)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(ended)
		return ended
	}
	if ended := ask("env_" + f.suffix); !slices.Equal(ended, []string{unrecorded.DeliveryID}) {
		t.Fatalf("while everyone has access: %v", ended)
	}
	for query, args := range map[string][]any{
		`UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=ANY($1::text[])`: {[]string{app, removed}},
		`DELETE FROM paperboat.phone_deliveries WHERE phone_id=$1`:                                           {phoneID(removed)}, // as auth does when it is removed
		`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`:                  {f.teamOne, mate},
	} {
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	if ended := ask("env_nobody"); len(ended) != 0 {
		t.Fatalf("another machine heard %v", ended)
	}
	want := []string{gone.DeliveryID, left.DeliveryID, unrecorded.DeliveryID}
	slices.Sort(want)
	if ended := ask("env_" + f.suffix); !slices.Equal(ended, want) {
		t.Fatalf("ended = %v, want %v", ended, want)
	}
	var rows int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.phone_deliveries WHERE source_machine_id=$1`, f.machine).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("%d deliveries are left, %v; want the kept one", rows, err)
	}
	if _, err := edge.UncollectableDeliveries(f.ctx, "env_"+f.suffix, make([]operationrevocation.HeldDelivery, operationrevocation.MaxHeldDeliveries+1)); err == nil {
		t.Fatal("an unbounded list was accepted")
	}
}

// hold_files counts for phones: a team that does not let its machines hold files refuses a new hold, and what already
// waits is not handed over. The person's own machines hold whatever the team says.
func TestHoldFilesPolicyCountsForPhonesPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	mate := addTeammate(t, f)
	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal", "files")
	session := "app_policy_" + f.suffix
	app := phoneID(session)
	addCLISession(t, f, session, mate, "app")
	if _, err := f.service.holdAppDelivery(f.ctx, mate, app, f.machine, "fb_policy", 1, 1, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if may, err := f.service.mayHoldForApp(f.ctx, mate, f.machine); err != nil || !may {
		t.Fatalf("by default a machine of the team holds = %v, %v", may, err)
	}
	if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.workspace_policies SET source=$2 WHERE team_id=$1`, f.teamOne, `{"hold_files":"own","rules":[]}`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.service.PrepareInboxAppDelivery(f.ctx, mate, app, f.machine, ""); !errors.Is(err, teaminbox.ErrHoldRefused) {
		t.Errorf("hold on a team machine = %v, want ErrHoldRefused", err)
	}
	if list, err := f.service.AppDeliveries(f.ctx, mate, session); err != nil || len(list) != 0 {
		t.Errorf("the app still lists %+v, %v", list, err)
	}
	var left int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.phone_deliveries WHERE phone_id=$1`, app).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d deliveries are left, %v", left, err)
	}
	if may, err := f.service.mayHoldForApp(f.ctx, f.account, f.machine); err != nil || !may {
		t.Errorf("the owner's own machine holds = %v, %v", may, err)
	}
}

// A held send can go to a teammate's machine: whoever hands it over reaches that machine through the team.
func TestHeldFilesGoToATeammatesMachinePostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	mate := addTeammate(t, f)
	session := "app_held_" + f.suffix
	addCLISession(t, f, session, mate, "app")
	leg := teaminbox.HeldSend{MachineID: f.machine, SourceMachineID: phoneID(session), Bytes: 33}
	if _, err := f.service.heldFilesGrant(f.ctx, mate, session, "request_"+f.suffix, leg); !errors.Is(err, ErrNotFound) {
		t.Fatalf("without the file right = %v, want ErrNotFound", err)
	}
	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal", "files")
	grant, err := f.service.heldFilesGrant(f.ctx, mate, session, "request_"+f.suffix, leg)
	if err != nil || grant.MachineID != f.machine || grant.DeliveryID != "request_"+f.suffix || grant.Descriptor.Auth.Token == "" {
		t.Fatalf("grant for %q on %q, %v", grant.DeliveryID, grant.MachineID, err)
	}
}
