package billing_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

// proWorkspace is a personal workspace on Pro with one online machine and its tunnels, oldest first.
type proWorkspace struct {
	t        *testing.T
	store    *db.DB
	service  *billing.WorkspaceService
	tunnels  *tunnelv1.SQLRepository
	x        string
	user     string
	machine  string
	web, tcp []string
	calls    int
}

func newProWorkspace(t *testing.T, web, tcp int) *proWorkspace {
	t.Helper()
	store := testStore(t)
	tunnels, err := tunnelv1.NewRepository(store)
	if err != nil {
		t.Fatal(err)
	}
	x := fmt.Sprint(time.Now().UnixNano())
	w := &proWorkspace{t: t, store: store, tunnels: tunnels, x: x, user: "fit_u_" + x, machine: "fit_m_" + x, service: billing.NewWorkspaceService(store, nil, "")}
	w.service.ConfigureNotificationMail(config.TransactionalMail{ConsoleOrigin: "https://console.example.test"})
	t.Cleanup(mailtest.On(t, store))
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE '%'||$1||'%'`,
			`DELETE FROM paperboat.announcements WHERE idempotency_key LIKE '%'||$1||'%'`,
			`DELETE FROM paperboat.billing_workspace_grants WHERE workspace_id LIKE '%'||$1`,
			`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id LIKE '%'||$1`,
			`DELETE FROM paperboat.billing_workspaces WHERE id LIKE '%'||$1`,
			`DELETE FROM paperboat.users WHERE id LIKE '%'||$1`,
		} {
			_, _ = store.SQL().ExecContext(context.Background(), q, x)
		}
	})
	insertUser(t, store, w.user, w.user+"@example.test")
	w.exec(`UPDATE paperboat.users SET email_verified=true WHERE id=$1`, w.user)
	key := sha256.Sum256([]byte(w.machine))
	w.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,online,seat_state,public_identity_key,configured_capabilities)
 VALUES($1,$2,$1,'linux','amd64','/workspace','online',true,'occupied',$3,ARRAY['tunnel_host']::text[])`, w.machine, w.user, base64.RawURLEncoding.EncodeToString(key[:]))
	w.exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,provider_customer_id,provider_subscription_id,product_code,state,quantity,period_start,period_end)
 VALUES('personal:'||$1::text,$1::text,'cus_'||$1::text,'sub_'||$1::text,'pro-month','active',1,now()-interval '20 days',now()+interval '10 days')`, w.user)
	w.fit() // the worker saw it on Pro
	port := 20000 + rand.IntN(8000)
	for i := range web + tcp {
		id := fmt.Sprintf("fit_t%02d_%s", i, x)
		if err := w.create(id, fmt.Sprintf("fit-%02d", i)); err != nil {
			t.Fatal(err)
		}
		if i < web {
			w.web = append(w.web, id)
			continue
		}
		w.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port)
 VALUES('tcp_'||$1,$1,'tcp','tcp','managed','fit.example.test','tcp','127.0.0.1:1',false,$2,$2,'listener_'||$1,$3)`, id, w.user, port+i)
		w.tcp = append(w.tcp, id)
	}
	return w
}

// freeRuns sets how many tunnels Free runs. After the workspace is made: opening the store loads the plans.
func (w *proWorkspace) freeRuns(n int) {
	limits.SetForTest(w.t, limits.Free, func(l *limits.Limits) { l.Publications = n })
}

func (w *proWorkspace) create(id, name string) error {
	endpoint := testutil.EndpointID(id)
	_, err := w.tunnels.Create(w.t.Context(), tunnelv1.CreateRecord{OperationID: "op_" + id, TunnelID: id, StableEndpointID: endpoint,
		StableEndpoint: "https://" + testutil.EndpointLabel(endpoint) + ".tunnels.example.test", AccountID: w.user, Name: name, AccessMode: tunnelv1.AccessPublic,
		Origin: tunnelv1.OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, IdempotencyKey: "create:" + id, RequestHash: sha256.Sum256([]byte(id)), ActorID: w.user, AuditActorID: w.machine,
		ActorType: "host", HostID: w.machine, RequestID: "req_" + id, CorrelationID: "corr_" + id, SourceMachineID: w.machine, AuditEventID: "aud_" + id})
	return err
}

func (w *proWorkspace) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.store.SQL().ExecContext(context.Background(), q, args...); err != nil {
		w.t.Fatalf("%v: %s", err, q)
	}
}

func (w *proWorkspace) text(q string, args ...any) (out string) {
	w.t.Helper()
	if err := w.store.SQL().QueryRowContext(context.Background(), q, args...).Scan(&out); err != nil {
		w.t.Fatalf("%v: %s", err, q)
	}
	return out
}

func (w *proWorkspace) fit() {
	w.t.Helper()
	if err := w.service.FitTunnels(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *proWorkspace) endPro() {
	w.t.Helper()
	w.exec(`UPDATE paperboat.billing_workspaces SET state='canceled',cancel_at_period_end=true,period_end=now()-interval '1 second' WHERE user_id=$1`, w.user)
}

func (w *proWorkspace) pay() {
	w.t.Helper()
	w.exec(`UPDATE paperboat.billing_workspaces SET state='active',cancel_at_period_end=false,renewal_grace_until=NULL,period_start=now(),period_end=now()+interval '30 days' WHERE user_id=$1`, w.user)
}

// person is what the owner's own pause or resume does.
func (w *proWorkspace) person(id, state string) error {
	w.t.Helper()
	w.calls++
	var generation int64
	if err := w.store.SQL().QueryRowContext(context.Background(), `SELECT generation FROM paperboat.tunnels WHERE id=$1`, id).Scan(&generation); err != nil {
		w.t.Fatal(err)
	}
	key := fmt.Sprintf("person_%d_%s", w.calls, w.x)
	_, err := w.tunnels.Transition(w.t.Context(), tunnelv1.StateRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: id, AccountID: w.user, DesiredState: state,
		ExpectedGeneration: generation, IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: w.user, AuditActorID: w.user, ActorType: "user", CorrelationID: key})
	return err
}

// want checks which tunnels run, and how many the plan paused and a person paused.
func (w *proWorkspace) want(what string, running []string, byPlan, byPerson int) {
	w.t.Helper()
	got := w.text(`SELECT coalesce(string_agg(id,',' ORDER BY id) FILTER (WHERE desired_state='active'),'')||' '||count(*) FILTER (WHERE paused_by_plan)||' '||count(*) FILTER (WHERE desired_state='paused' AND NOT paused_by_plan)
 FROM paperboat.tunnels WHERE account_id=$1 AND deleted_at IS NULL`, w.user)
	if want := fmt.Sprintf("%s %d %d", strings.Join(running, ","), byPlan, byPerson); got != want {
		w.t.Fatalf("%s:\n got %s\nwant %s", what, got, want)
	}
}

func (w *proWorkspace) notices(prefix string) string {
	w.t.Helper()
	return w.text(`SELECT coalesce(string_agg(body,'|'),'') FROM paperboat.announcements WHERE audience_kind='user' AND audience_value=$1 AND starts_with(idempotency_key,$2)`, w.user, prefix)
}

func (w *proWorkspace) mails(prefix string) string {
	w.t.Helper()
	return w.text(`SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE starts_with(mail_id,$1)`, prefix+w.user)
}

func refusedAt(t *testing.T, what string, err error, kind planlimits.Kind, limit int) {
	t.Helper()
	var l *planlimits.LimitError
	if !errors.As(err, &l) || l.Kind != kind || l.Limit != limit {
		t.Fatalf("%s: %v, want the %s limit of %d", what, err, kind, limit)
	}
}

func joined(lists ...[]string) (out []string) {
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

func TestTunnelsPauseWhenProEndsAndComeBackPostgres(t *testing.T) {
	w := newProWorkspace(t, 50, 3)
	if err := w.person(w.web[2], tunnelv1.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	kept := joined(w.web[:2], w.web[3:])
	w.fit()
	w.want("on Pro", joined(kept, w.tcp), 0, 1)

	w.exec(`UPDATE paperboat.billing_workspaces SET cancel_at_period_end=true,period_end='2100-01-05T10:00:00Z' WHERE user_id=$1`, w.user)
	w.fit()
	if got := w.notices("pro-ending:"); got != "" {
		t.Fatalf("told long before the end: %s", got)
	}
	w.exec(`UPDATE paperboat.billing_workspaces SET period_end=now()+interval '2 days' WHERE user_id=$1`, w.user)
	w.fit()
	w.fit()
	if got := w.notices("pro-ending:"); !strings.HasPrefix(got, "Pro ends on ") || strings.Contains(got, "|") ||
		!strings.HasSuffix(got, ". Then your TCP and UDP tunnels pause, and only your 10 oldest web tunnels keep running. Nothing is deleted.") {
		t.Fatalf("before the end: %q", got)
	}
	if got := w.mails("pro-ending:"); got != "1" {
		t.Fatalf("%s mails before the end, want 1", got)
	}
	w.want("before the end", joined(kept, w.tcp), 0, 1)

	w.endPro()
	w.fit()
	w.want("Pro ended", kept[:10], 42, 1)
	w.fit()
	w.want("run twice", kept[:10], 42, 1)
	if got := w.notices("tunnels-paused:"); got != "42 tunnels are paused because Pro ended. They start again by themselves when you upgrade." {
		t.Fatalf("after the end: %q", got)
	}
	if got := w.mails("tunnels-paused:"); got != "1" {
		t.Fatalf("%s mails after the end, want 1", got)
	}
	if got := w.text(`SELECT count(*) FROM paperboat.audit_events WHERE event_type='tunnel.paused' AND actor_type='system' AND resource_id LIKE '%'||$1`, w.x); got != "42" {
		t.Fatalf("%s pauses in the audit log, want 42", got)
	}

	// Ten of their own: one makes room for another, and nothing takes the room before they choose.
	refusedAt(t, "an eleventh", w.person(kept[20], tunnelv1.DesiredActive), planlimits.Publications, 10)
	refusedAt(t, "a TCP tunnel", w.person(w.tcp[0], tunnelv1.DesiredActive), planlimits.RawTunnels, 0)
	if err := w.person(kept[0], tunnelv1.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	w.fit()
	w.want("one paused", kept[1:10], 42, 2)
	if err := w.person(kept[20], tunnelv1.DesiredActive); err != nil {
		t.Fatal(err)
	}
	// Pausing what the plan paused makes it the person's choice; deleting ends the mark.
	if err := w.person(kept[21], tunnelv1.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	if err := w.person(kept[22], tunnelv1.DesiredDeleted); err != nil {
		t.Fatal(err)
	}
	w.fit()
	w.want("their own ten", joined(kept[1:10], kept[20:21]), 39, 3)

	w.pay()
	w.fit()
	w.want("paid again", joined(kept[1:21], kept[23:], w.tcp), 0, 3)
	if got := w.notices("tunnels-paused:"); got != "" {
		t.Fatalf("still says paused after paying: %q", got)
	}
}

// A payment that arrives while the tunnels pause wins, with several servers at work.
func TestPaymentDuringTheTunnelPauseWinsPostgres(t *testing.T) {
	w := newProWorkspace(t, 25, 1)
	w.endPro()
	var servers sync.WaitGroup
	failures := make(chan error, 2)
	for range 2 {
		servers.Go(func() { failures <- w.service.FitTunnels(context.Background()) })
	}
	for deadline := time.Now().Add(20 * time.Second); w.text(`SELECT count(*) FROM paperboat.tunnels WHERE account_id=$1 AND paused_by_plan`, w.user) == "0"; {
		if time.Now().After(deadline) {
			t.Fatal("nothing paused")
		}
	}
	w.pay()
	servers.Wait()
	for range 2 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
	w.fit()
	w.want("paid during the pause", joined(w.web, w.tcp), 0, 0)
}

func TestFailedPaymentPausesTunnelsAfterTheGracePostgres(t *testing.T) {
	w := newProWorkspace(t, 4, 0)
	w.freeRuns(2)
	// The paid period is over and Stripe has not told about the renewal yet: nothing is decided.
	w.exec(`UPDATE paperboat.billing_workspaces SET period_end=now()-interval '5 minutes' WHERE user_id=$1`, w.user)
	w.fit()
	w.want("renewal on its way", w.web, 0, 0)
	w.exec(`UPDATE paperboat.billing_workspaces SET state='past_due',period_start=now(),period_end=now()+interval '30 days',renewal_grace_until=now()+interval '7 days' WHERE user_id=$1`, w.user)
	w.fit()
	w.want("in the grace", w.web, 0, 0)
	if got := w.notices("pro-ending:"); !strings.HasPrefix(got, "Your payment failed. Unless it is paid, Pro ends on ") || !strings.HasSuffix(got, ". Then only your 2 oldest web tunnels keep running. Nothing is deleted.") {
		t.Fatalf("in the grace: %q", got)
	}
	w.pay()
	w.fit()
	if got := w.notices("pro-ending:"); got != "" {
		t.Fatalf("still says Pro ends after paying: %q", got)
	}
	w.exec(`UPDATE paperboat.billing_workspaces SET state='past_due',renewal_grace_until=now()-interval '1 second' WHERE user_id=$1`, w.user)
	w.fit()
	w.want("the grace is over", w.web[:2], 2, 0)
}

func TestOwnServersAndOverridesKeepTunnelsRunningPostgres(t *testing.T) {
	grant := func(w *proWorkspace, kind string, amount int) {
		w.exec(`INSERT INTO paperboat.billing_workspace_grants(id,workspace_id,kind,amount,reason,created_by) VALUES($1,'personal:'||$2,$3,$4,'test','test')`, kind+"_"+w.x, w.user, kind, amount)
	}
	t.Run("own servers", func(t *testing.T) {
		w := newProWorkspace(t, 4, 2)
		w.freeRuns(2)
		node := "fit_sh_" + w.x
		w.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,public_ingress_ipv4,public_ingress_verified_at)
 VALUES($1,'default','1.0','epoch','ready',true,now()+interval '10 minutes','home',$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour','192.0.2.1',now())`, node)
		w.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($1||'h'),2),'hex'),'\x00',$1,'tunnel','account',$2,$1,true)`, node, w.user)
		t.Cleanup(func() {
			_, _ = w.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, node)
			_, _ = w.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
		})
		testutil.OwnRegionDomain(t, w.store.SQL(), w.user, "", "home")
		w.exec(`INSERT INTO paperboat.selfhost_pool_policies(capability,mode,scope_kind,scope_id,installation_ids) VALUES('tunnel','self-hosted-only','account',$1,ARRAY[$2])`, w.user, node)
		w.endPro()
		w.fit()
		w.want("own servers", joined(w.web, w.tcp), 0, 0)
		if got := w.notices(""); got != "" {
			t.Fatalf("told although nothing pauses: %q", got)
		}
	})
	t.Run("override", func(t *testing.T) {
		w := newProWorkspace(t, 5, 2)
		w.freeRuns(2)
		grant(w, "publications", 4)
		grant(w, "raw_tunnels", 1)
		w.endPro()
		w.fit()
		w.want("overrides", joined(w.web[:4]), 3, 0)
		if got := w.mails("tunnels-paused:"); got != "1" {
			t.Fatalf("%s mails when Pro ended, want 1", got)
		}
		// More room lets the oldest that wait run again; its end pauses them.
		w.exec(`UPDATE paperboat.billing_workspace_grants SET amount=6 WHERE id=$1`, "publications_"+w.x)
		w.fit()
		w.want("a higher override", joined(w.web, w.tcp[:1]), 1, 0)
		w.exec(`UPDATE paperboat.billing_workspace_grants SET revoked_at=now(),revoked_by='test' WHERE workspace_id='personal:'||$1`, w.user)
		w.fit()
		w.want("overrides ended", w.web[:2], 5, 0)
		if got := w.mails("tunnels-paused:"); got != "2" {
			t.Fatalf("%s mails after a second pause, want 2", got)
		}
		// The server that paused them stopped before it could tell: the next one does, once.
		w.exec(`UPDATE paperboat.billing_workspaces SET tunnel_basis_next=tunnel_basis,tunnels_paused_at=now() WHERE user_id=$1`, w.user)
		w.fit()
		w.fit()
		if got := w.mails("tunnels-paused:"); got != "3" {
			t.Fatalf("%s mails after a server took over, want 3", got)
		}
	})
}

// A temporary tunnel can only be paused by the plan; its owner may start it again when there is room, and its end stays.
func TestTemporaryTunnelPausedByItsPlanPostgres(t *testing.T) {
	w := newProWorkspace(t, 1, 0)
	w.freeRuns(1)
	id, ends := "fit_tmp_"+w.x, time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	testutil.LeasedTunnel{ID: id, Host: testutil.EndpointLabel(id) + ".tunnels.example.test", Account: w.user, Machine: w.machine, Expires: ends}.Insert(t, w.store.SQL())
	if err := w.person(id, tunnelv1.DesiredPaused); !errors.Is(err, tunnelv1.ErrTemporary) {
		t.Fatalf("a person paused a temporary tunnel: %v", err)
	}
	w.endPro()
	w.fit()
	w.want("Pro ended", w.web, 1, 0)
	views, err := w.tunnels.Views(t.Context(), []string{id})
	if err != nil || !views[id].PausedByPlan || views[id].Lease == nil || views[id].Lease.State != "paused" || views[id].ExpiresAt == nil || !views[id].ExpiresAt.Equal(ends) {
		t.Fatalf("view %+v, %v", views[id], err)
	}
	refusedAt(t, "no room", w.person(id, tunnelv1.DesiredActive), planlimits.Publications, 1)
	if err := w.person(w.web[0], tunnelv1.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	if err := w.person(id, tunnelv1.DesiredActive); err != nil {
		t.Fatal(err)
	}
	w.want("chosen", []string{id}, 0, 1)
}

// Made permanent while paused, it stays paused for the same reason, and nothing is left to wait for.
func TestPlanPausedTemporaryTunnelMadePermanentPostgres(t *testing.T) {
	w := newProWorkspace(t, 1, 0)
	w.freeRuns(1)
	id := "fit_perm_" + w.x
	testutil.LeasedTunnel{ID: id, Host: testutil.EndpointLabel(id) + ".tunnels.example.test", Account: w.user, Machine: w.machine, Expires: time.Now().Add(time.Hour)}.Insert(t, w.store.SQL())
	w.endPro()
	w.fit()
	w.want("Pro ended", w.web, 1, 0)
	made, err := w.tunnels.MakeLasting(t.Context(), tunnelv1.LastingRecord{OperationID: "op_" + id, AuditEventID: "aud_" + id, TunnelID: id, Name: "kept", IdempotencyKey: id,
		RequestHash: sha256.Sum256([]byte(id)), Account: w.user, ActorID: w.user, AuditActorID: w.user, ActorType: "user", CorrelationID: id})
	if err != nil {
		t.Fatal(err)
	}
	if made.Operation.State != "succeeded" || made.Tunnel.SummaryCode != "paused" || !made.Tunnel.PausedByPlan {
		t.Fatalf("operation %s, summary %s, by plan %v", made.Operation.State, made.Tunnel.SummaryCode, made.Tunnel.PausedByPlan)
	}
	w.want("permanent", w.web, 1, 0)
}

// A workspace nobody looked at while it was on Pro has to fit Free all the same.
func TestTunnelsPauseWhenTheEndOfProWasNotSeenPostgres(t *testing.T) {
	w := newProWorkspace(t, 2, 1)
	w.freeRuns(1)
	w.endPro()
	w.exec(`UPDATE paperboat.billing_workspaces SET tunnel_basis=NULL WHERE user_id=$1`, w.user)
	w.fit()
	w.want("first look", w.web[:1], 2, 0)
}

// A tunnel that ended starts no more, takes no place and is not counted; given a new end on Pro, it runs again.
func TestEndedTunnelPausedByItsPlanStaysEndedPostgres(t *testing.T) {
	w := newProWorkspace(t, 4, 0)
	w.freeRuns(1)
	w.endPro()
	w.fit()
	w.want("Pro ended", w.web[:1], 3, 0)
	w.exec(`UPDATE paperboat.tunnels SET expires_at=created_at+interval '1 microsecond' WHERE id=$1`, w.web[1])
	w.exec(`INSERT INTO paperboat.billing_workspace_grants(id,workspace_id,kind,amount,reason,created_by) VALUES('ended_'||$1,'personal:'||$2,'publications',2,'test','test')`, w.x, w.user)
	w.fit()
	w.want("one more place", joined(w.web[:1], w.web[2:3]), 2, 0)
	if got := w.notices("tunnels-paused:"); !strings.HasPrefix(got, "1 tunnel is paused ") {
		t.Fatalf("counts an ended tunnel: %q", got)
	}
	w.exec(`UPDATE paperboat.billing_workspace_grants SET revoked_at=now(),revoked_by='test' WHERE workspace_id='personal:'||$1`, w.user)
	w.pay()
	w.fit()
	w.want("paid", joined(w.web[:1], w.web[2:]), 1, 0)
	w.exec(`UPDATE paperboat.tunnels SET expires_at=NULL WHERE id=$1`, w.web[1])
	w.fit()
	w.want("extended", w.web, 0, 0)
}

// A tunnel counts while it is on: a paused and an ended one beside ten that run take no place, and the machine plays no part.
func TestOnlyTunnelsThatAreOnCountPostgres(t *testing.T) {
	w := newProWorkspace(t, 12, 0)
	if err := w.person(w.web[0], tunnelv1.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE paperboat.tunnels SET expires_at=created_at+interval '1 microsecond' WHERE id=$1`, w.web[1])
	w.exec(`UPDATE paperboat.billing_workspaces SET cancel_at_period_end=true,period_end=now()+interval '1 day' WHERE user_id=$1`, w.user)
	w.fit()
	w.endPro()
	for _, online := range []bool{true, false, true} {
		w.exec(`UPDATE paperboat.user_machines SET online=$2,state=CASE WHEN $2 THEN 'online' ELSE 'offline' END WHERE id=$1`, w.machine, online)
		w.fit()
		w.want(fmt.Sprintf("ten run, online %v", online), w.web[1:], 0, 1) // the ended one is not touched either
		refusedAt(t, "resuming an eleventh", w.person(w.web[0], tunnelv1.DesiredActive), planlimits.Publications, 10)
		refusedAt(t, "a new eleventh", w.create(fmt.Sprintf("fit_new_%d_%s", w.calls, w.x), fmt.Sprintf("new-%d", w.calls)), planlimits.Publications, 10)
	}
	if got := w.notices(""); got != "" {
		t.Fatalf("told although nothing pauses: %q", got)
	}
	if err := w.person(w.web[5], tunnelv1.DesiredPaused); err != nil {
		t.Fatal(err)
	}
	if err := w.person(w.web[0], tunnelv1.DesiredActive); err != nil {
		t.Fatal(err)
	}
	w.fit()
	w.want("another in its place", joined(w.web[:5], w.web[6:]), 0, 1)
}

// A payment that lands while the warning waits for the tunnels' lock takes the warning back.
func TestNoWarningWhenTheEndOfProIsCalledOffPostgres(t *testing.T) {
	w := newProWorkspace(t, 2, 0)
	w.freeRuns(1)
	w.exec(`UPDATE paperboat.billing_workspaces SET cancel_at_period_end=true,period_end=now()+interval '1 day' WHERE user_id=$1`, w.user)
	done := make(chan error, 1)
	if err := w.store.InReadCommittedTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
		if _, _, err := planlimits.LockTunnelLimitsTx(ctx, tx, w.user); err != nil {
			return err
		}
		go func() { done <- w.service.FitTunnels(context.Background()) }()
		for deadline := time.Now().Add(20 * time.Second); w.text(`SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted
 AND (classid::bigint<<32)|objid::bigint=hashtextextended('personal:'||$1||'/publications',7311)`, w.user) == "0"; {
			if time.Now().After(deadline) {
				t.Fatal("the warning never waited")
			}
		}
		w.pay()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := w.notices("pro-ending:") + w.mails("pro-ending:"); got != "0" {
		t.Fatalf("told that Pro ends after paying: %q", got)
	}
}
