package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type nameFixture struct {
	*tunnelPostgresFixture
	t     *testing.T
	calls int
}

func (f *nameFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.database.SQL().ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
}

func (f *nameFixture) name(label string) string {
	tail := strings.ReplaceAll(f.suffix, "_", "")
	return label + tail[len(tail)-8:] + ".tunnels.example.test"
}

func (f *nameFixture) create(id, name, account, host string) error {
	key := id + "_" + f.suffix
	_, err := f.repository.Create(f.t.Context(), CreateRecord{OperationID: "op_" + key, TunnelID: key, StableEndpointID: testutil.EndpointID(key), StableEndpoint: "https://" + name, ChosenAddress: true,
		AccountID: account, Name: id, AccessMode: AccessPublic, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"},
		IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: host, ActorType: "host", HostID: host,
		RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: host, AuditEventID: "aud_" + key})
	return err
}

func (f *nameFixture) tunnel(id string) (generation int64) {
	f.t.Helper()
	if err := f.database.SQL().QueryRowContext(f.t.Context(), `SELECT generation FROM paperboat.tunnels WHERE id=$1`, id+"_"+f.suffix).Scan(&generation); err != nil {
		f.t.Fatal(err)
	}
	return generation
}

func (f *nameFixture) state(id, account, state string) {
	f.t.Helper()
	if err := f.turn(id, account, state); err != nil {
		f.t.Fatal(err)
	}
}

func (f *nameFixture) turn(id, account, state string) error {
	f.t.Helper()
	f.calls++
	key := fmt.Sprintf("state_%d_%s", f.calls, f.suffix)
	_, err := f.repository.Transition(f.t.Context(), StateRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: id + "_" + f.suffix, AccountID: account, DesiredState: state,
		ExpectedGeneration: f.tunnel(id), IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: account, ActorType: "user", CorrelationID: key})
	return err
}

func (f *nameFixture) expire(id string) {
	f.t.Helper()
	f.calls++
	f.exec(`UPDATE paperboat.tunnels SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE id=$1`, id+"_"+f.suffix)
	if _, err := f.repository.ReconcileExpired(f.t.Context(), ExpiryRecord{Limit: 200, ActorID: "expiry", ActorType: "system", CorrelationID: fmt.Sprintf("expire_%d_%s", f.calls, f.suffix)}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *nameFixture) extend(id, account string) error {
	until := time.Now().UTC().Add(time.Hour)
	return f.patch(id, account, PatchRecord{ExpiresAt: &until, ExpirySet: true})
}

func (f *nameFixture) patch(id, account string, change PatchRecord) error {
	f.calls++
	key := fmt.Sprintf("patch_%d_%s", f.calls, f.suffix)
	_, err := f.repository.Patch(f.t.Context(), PatchRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: id + "_" + f.suffix, AccountID: account,
		Name: change.Name, AccessMode: change.AccessMode, Subdomain: change.Subdomain, AddressPolicy: change.AddressPolicy, ExpiresAt: change.ExpiresAt, ExpirySet: change.ExpirySet,
		ExpectedGeneration: f.tunnel(id), IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: account, ActorType: "user", CorrelationID: key, Now: time.Now().UTC()})
	return err
}

// add gives a tunnel another name; reserved names are as configured.
func (f *nameFixture) add(id, route, name, account, host string) (ResourceMutationRecord, error) {
	record := tunnelRouteInput(f.tunnelPostgresFixture, account, host, id+"_"+f.suffix, "rte_"+route+"_"+f.suffix, route, name)
	record.MatchType, record.ReservedSubdomains = "managed", map[string]struct{}{"admin": {}}
	return f.repository.CreateResourceRoute(f.t.Context(), record)
}

// settle ends the two minutes in which the edges may still route a freed name to its last machine.
func (f *nameFixture) settle(name string) {
	f.t.Helper()
	f.exec(`UPDATE paperboat.tunnel_address_holds SET until=now()-interval '1 second' WHERE hostname=$1 AND kind='released'`, name)
}

func (f *nameFixture) free(account, name string, want bool) {
	f.t.Helper()
	if check, err := f.repository.CheckNewAddress(f.t.Context(), account, name); err != nil || check.Free != want {
		f.t.Fatalf("%s sees %s free = %v, %v; want %v", account, name, check.Free, err, want)
	}
}

// A name belongs to nobody once its tunnel has ended, however it ended, and to its tunnel until then.
func TestEndedTunnelsGiveUpTheirNamesOnPostgres(t *testing.T) {
	f := &nameFixture{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	other, otherHost := f.addAccount(t, "names")

	for id, end := range map[string]func(id, name string){
		"deleted": func(id, _ string) { f.state(id, account, DesiredDeleted) },
		"expired": func(id, _ string) { f.expire(id) },
		"machine": func(id, _ string) { // the removal's worker deletes the machine's tunnels
			f.exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, id+"_"+f.suffix)
		},
	} {
		name := f.name(id)
		if err := f.create(id, name, account, host); err != nil {
			t.Fatal(err)
		}
		f.exec(`INSERT INTO paperboat.edge_refusals(hostname,edge_node_id,hour,refused) VALUES($1,'edge',date_trunc('hour',now()),5)`, name)
		f.state(id, account, DesiredPaused)
		f.exec(`UPDATE paperboat.user_machines SET online=false,state='offline' WHERE id=$1`, host)
		f.free(other, name, false)
		if err := f.create("early-"+id, name, other, otherHost); !errors.Is(err, ErrSubdomainTaken) {
			t.Fatalf("%s: a paused tunnel's name was given away: %v", id, err)
		}
		f.exec(`UPDATE paperboat.user_machines SET online=true,state='online' WHERE id=$1`, host)
		f.state(id, account, DesiredActive)
		end(id, name)
		f.free(other, name, false) // the edges may still know the old tunnel
		f.settle(name)
		f.free(other, name, true)
		if err := f.create("next-"+id, name, other, otherHost); err != nil {
			t.Fatalf("%s: the next owner: %v", id, err)
		}
		var owner string
		var refusals int
		if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT (SELECT resource_id FROM paperboat.managed_hostnames WHERE hostname=$1),(SELECT count(*) FROM paperboat.edge_refusals WHERE hostname=$1)`, name).Scan(&owner, &refusals); err != nil || owner != "next-"+id+"_"+f.suffix || refusals != 0 {
			t.Fatalf("%s: the name is %s's with %d refusals of before, %v", id, owner, refusals, err)
		}
	}

	// The expired tunnel is still listed. It shows and reaches nothing of the new owner.
	expired, err := f.repository.Get(t.Context(), account, "expired_"+f.suffix)
	if err != nil || expired.StableEndpoint != "" {
		t.Fatalf("the expired tunnel shows %q, %v", expired.StableEndpoint, err)
	}
	routes, err := f.repository.ListResourceRoutes(t.Context(), account, "expired_"+f.suffix, nil, 10)
	if err != nil || len(routes) != 1 || routes[0].MatchHostname.Valid {
		t.Fatalf("its routes show %+v, %v", routes, err)
	}
	// The workspace itself need not wait, and of two at once one gets it.
	name := f.name("mine")
	if err := f.create("mine", name, account, host); err != nil {
		t.Fatal(err)
	}
	f.state("mine", account, DesiredDeleted)
	errs := make(chan error, 2)
	for _, id := range []string{"second", "third"} {
		go func() { errs <- f.create(id, name, account, host) }()
	}
	if a, b := <-errs, <-errs; (a == nil) == (b == nil) {
		t.Fatalf("both or neither got the name: %v, %v", a, b)
	}

	// A name freed and claimed by another resource kind (a preview) is hidden on the ended tunnel;
	// a live tunnel sharing its machine's name keeps showing it.
	previewName := f.name("prev")
	if err := f.create("prev", previewName, account, host); err != nil {
		t.Fatal(err)
	}
	f.expire("prev")
	f.settle(previewName)
	f.exec(`SELECT paperboat.claim_managed_hostname($1,'preview',$2)`, previewName, "prv_other_"+f.suffix)
	prev, err := f.repository.Get(t.Context(), account, "prev_"+f.suffix)
	if err != nil || prev.StableEndpoint != "" {
		t.Fatalf("the ended tunnel whose name a preview took shows %q, %v", prev.StableEndpoint, err)
	}
	prevRoutes, err := f.repository.ListResourceRoutes(t.Context(), account, "prev_"+f.suffix, nil, 10)
	if err != nil || len(prevRoutes) != 1 || prevRoutes[0].MatchHostname.Valid {
		t.Fatalf("its routes show %+v, %v", prevRoutes, err)
	}
	machineName := f.name("mown")
	if err := f.create("mown", machineName, account, host); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.managed_hostnames SET resource_kind='machine',resource_id=$2,machine_id=$2,port=3000 WHERE hostname=$1`, machineName, host)
	mown, err := f.repository.Get(t.Context(), account, "mown_"+f.suffix)
	if err != nil || mown.StableEndpoint != "https://"+machineName {
		t.Fatalf("a live tunnel using its machine's name shows %q, %v", mown.StableEndpoint, err)
	}
	mownRoutes, err := f.repository.ListResourceRoutes(t.Context(), account, "mown_"+f.suffix, nil, 10)
	if err != nil || len(mownRoutes) != 1 || mownRoutes[0].MatchHostname.String != machineName {
		t.Fatalf("its routes show %+v, %v", mownRoutes, err)
	}
}

// A tunnel may have more names under the global domain; they come and go with its routes and with the tunnel.
func TestTunnelHoldsMoreNamesOnPostgres(t *testing.T) {
	f := &nameFixture{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	other, otherHost := f.addAccount(t, "more")
	own, extra := f.name("own"), f.name("extra")
	if err := f.create("many", own, account, host); err != nil {
		t.Fatal(err)
	}
	if err := f.create("theirs", f.name("theirs"), other, otherHost); err != nil {
		t.Fatal(err)
	}
	added, err := f.add("many", "extra", extra, account, host)
	if err != nil || added.Route.MatchType != "managed" || added.Route.MatchHostname.String != extra {
		t.Fatalf("another name = %+v, %v", added.Route, err)
	}
	for name, want := range map[string]error{extra: ErrSubdomainTaken, own: ErrSubdomainTaken, "admin.tunnels.example.test": ErrSubdomainReserved,
		"ab.tunnels.example.test": ErrSubdomainInvalid, "deep." + own: ErrForeignHostname, "app.example.test": ErrForeignHostname} {
		if _, err := f.add("theirs", "no"+testutil.EndpointLabel(testutil.EndpointID(name)), name, other, otherHost); !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", name, err, want)
		}
	}
	var held bool
	has := func(id, name string, want bool) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_has_name($1,$2))`, id+"_"+f.suffix, name).Scan(&held); err != nil || held != want {
			t.Fatalf("%s has %s = %v, %v; want %v", id, name, held, err, want)
		}
	}
	has("many", extra, true)
	has("theirs", extra, false)

	// Expired: all its names are free.
	f.expire("many")
	has("many", own, false)
	has("many", extra, false)
	f.settle(extra)
	if _, err := f.add("theirs", "taken", extra, other, otherHost); err != nil {
		t.Fatal(err)
	}
	has("theirs", extra, true)

	// The last route at a name gives it up; the tunnel's own address stays.
	taken := tunnelRouteInput(f.tunnelPostgresFixture, other, otherHost, "theirs_"+f.suffix, "rte_taken_"+f.suffix, "taken", extra)
	taken.OperationID, taken.AuditEventID, taken.IdempotencyKey = "op_drop_"+f.suffix, "aud_drop_"+f.suffix, "drop:"+f.suffix
	taken.RequestHash, taken.ExpectedGeneration = sha256.Sum256([]byte("drop")), 1
	if _, err := f.repository.DeleteResourceRoute(t.Context(), taken); err != nil {
		t.Fatal(err)
	}
	has("theirs", extra, false)
	has("theirs", f.name("theirs"), true)
	f.free(account, extra, false)
	f.settle(extra)
	f.free(account, extra, true)
}

// A running tunnel counts as one, and one more for each additional name on the global domain, not for its own domains; the names on the
// global domain, of paused tunnels too, are at most twice that.
func TestAddressesAndNamesCountOnPostgres(t *testing.T) {
	f := &nameFixture{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	limits.SetForTest(t, limits.Free, func(l *limits.Limits) { l.Publications = 3 })
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	refused := func(what string, err error, kind planlimits.Kind, limit, used int) {
		t.Helper()
		var l *planlimits.LimitError
		if !errors.As(err, &l) || l.Kind != kind || l.Limit != limit || l.Used != used {
			t.Fatalf("%s = %v (%+v), want a refusal of %s at %d of %d", what, err, l, kind, used, limit)
		}
	}
	domain := "count-" + strings.ReplaceAll(f.suffix, "_", "-") + ".example.test"
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), account, "", domain)
	bind := func(id, route, hostname, match string) error {
		key := "dom_" + testutil.EndpointLabel(testutil.EndpointID(hostname)) + f.suffix
		_, err := f.repository.CreateResourceDomain(t.Context(), DomainRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, AccountID: account, TunnelID: id + "_" + f.suffix,
			DomainID: key, RouteID: route, Hostname: hostname, MatchType: match, ChallengeReference: "dns-challenge://" + key, DNSTarget: "target.example.test",
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: host, ActorType: "host",
			RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: host, Now: f.now})
		return err
	}
	if err := f.create("a", f.name("aaa"), account, host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.add("a", "two", f.name("two"), account, host); err != nil {
		t.Fatal(err)
	}
	path := tunnelRouteInput(f.tunnelPostgresFixture, account, host, "a_"+f.suffix, "rte_path_"+f.suffix, "path", f.name("two"))
	path.MatchType, path.PathPrefix = "managed", nullableString("/docs")
	if _, err := f.repository.CreateResourceRoute(t.Context(), path); err != nil { // the same address
		t.Fatal(err)
	}
	if err := bind("a", newRouteID("a_"+f.suffix), "*."+domain, "one_label_wildcard"); err != nil {
		t.Fatal(err)
	}
	if err := bind("a", newRouteID("a_"+f.suffix), domain, "exact"); err != nil { // own domains count nothing
		t.Fatal(err)
	}
	if _, err := f.add("a", "three", f.name("three"), account, host); err != nil {
		t.Fatal(err)
	}
	if err := bind("a", newRouteID("a_"+f.suffix), "app."+domain, "exact"); err != nil {
		t.Fatalf("an own domain at the limit: %v", err)
	}
	_, err := f.add("a", "four", f.name("four"), account, host)
	refused("a third additional name", err, planlimits.Publications, 3, 3)
	refused("another tunnel", f.create("b", f.name("bbb"), account, host), planlimits.Publications, 3, 3)

	// Paused it does not run, and its three names are still held.
	f.state("a", account, DesiredPaused)
	for _, id := range []string{"b", "c", "d"} {
		if err := f.create(id, f.name(id+id+id), account, host); err != nil {
			t.Fatal(err)
		}
	}
	f.calls++
	key := "resume_" + f.suffix
	_, err = f.repository.Transition(t.Context(), StateRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: "a_" + f.suffix, AccountID: account, DesiredState: DesiredActive,
		ExpectedGeneration: f.tunnel("a"), IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: account, ActorType: "user", CorrelationID: key})
	refused("resuming all three", err, planlimits.Publications, 3, 3)
	f.state("d", account, DesiredPaused)
	refused("a seventh name", f.create("e", f.name("eee"), account, host), planlimits.Names, 6, 6)
	patchRoute := func(id, route, hostname, state string) error {
		t.Helper()
		f.calls++
		key := fmt.Sprintf("rpatch_%d_%s", f.calls, f.suffix)
		var gen int64
		if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT generation FROM paperboat.tunnel_routes WHERE id=$1`, "rte_"+route+"_"+f.suffix).Scan(&gen); err != nil {
			t.Fatal(err)
		}
		in := tunnelRouteInput(f.tunnelPostgresFixture, account, host, id+"_"+f.suffix, "rte_"+route+"_"+f.suffix, route, "")
		in.OperationID, in.AuditEventID, in.IdempotencyKey, in.CorrelationID = "op_"+key, "aud_"+key, key, key
		in.RequestHash, in.ExpectedGeneration = sha256.Sum256([]byte(key)), gen
		in.ReservedSubdomains = map[string]struct{}{"admin": {}}
		if hostname != "" {
			in.MatchType, in.MatchTypeSet = "managed", true
			in.Hostname, in.HostnameSet = nullableString(hostname), true
		}
		if state != "" {
			in.DesiredState, in.DesiredStateSet = state, true
		}
		_, err := f.repository.PatchResourceRoute(t.Context(), in)
		return err
	}
	// At the names cap, replacing a shared name still needs a new slot; replacing the sole route's name does not.
	refused("replacing a shared name at the cap", patchRoute("a", "two", f.name("swap2"), ""), planlimits.Names, 6, 6)
	if err := patchRoute("a", "three", f.name("swap3"), ""); err != nil {
		t.Fatalf("replacing a sole-holder name at the cap: %v", err)
	}
	var names int
	if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.managed_hostnames WHERE resource_kind='tunnel' AND resource_id=$1`, "a_"+f.suffix).Scan(&names); err != nil || names != 3 {
		t.Fatalf("tunnel a holds %d names after swap, %v; want 3", names, err)
	}
	f.expire("d")
	if err := f.create("e", f.name("eee"), account, host); err != nil {
		t.Fatalf("an expired tunnel's name counted: %v", err)
	}

	// A turned-off extra-name route still holds its name, does not count toward the running limit,
	// and re-enabling it is checked against the running limit.
	if err := patchRoute("a", "three", "", "disabled"); err != nil {
		t.Fatalf("disabling an extra-name route: %v", err)
	}
	f.state("c", account, DesiredPaused)
	f.state("e", account, DesiredPaused)
	if err := f.turn("a", account, DesiredActive); err != nil {
		t.Fatalf("resuming tunnel a with one extra name disabled: %v", err)
	}
	if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.managed_hostnames WHERE resource_kind='tunnel' AND resource_id=$1`, "a_"+f.suffix).Scan(&names); err != nil || names != 3 {
		t.Fatalf("tunnel a holds %d names with a route disabled, %v; want 3", names, err)
	}
	refused("re-enabling an extra name at the limit", patchRoute("a", "three", "", "active"), planlimits.Publications, 3, 3)
	f.state("b", account, DesiredPaused)
	if err := patchRoute("a", "three", "", "active"); err != nil {
		t.Fatalf("re-enabling an extra name with room: %v", err)
	}
}

// Ended means done, however the tunnel ended and whether it ran or was paused: every change is refused, and deleting it is all
// that is left. Its end can be moved until then.
func TestEndedTunnelsNeverChangeOnPostgres(t *testing.T) {
	f := &nameFixture{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	revoke := func(at string) { f.exec(`UPDATE paperboat.user_machines SET revoked_at=`+at+` WHERE id=$1`, host) }
	for id, end := range map[string]func(id string){
		"ran":     f.expire,
		"stopped": func(id string) { f.state(id, account, DesiredPaused); f.expire(id) },
		"unswept": func(id string) { // past its end, before the worker has seen it
			f.exec(`UPDATE paperboat.tunnels SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE id=$1`, id+"_"+f.suffix)
		},
		"removed": func(string) { revoke("now()") },
	} {
		if err := f.create(id, f.name(id), account, host); err != nil {
			t.Fatal(err)
		}
		if err := f.extend(id, account); err != nil {
			t.Fatalf("%s: moving the end of a tunnel that runs: %v", id, err)
		}
		end(id)
		name, public, label := "new-"+id, AccessPrivate, "label"+id
		_, added := f.add(id, "more"+id, f.name("more"+id), account, host)
		route := tunnelRouteInput(f.tunnelPostgresFixture, account, host, id+"_"+f.suffix, newRouteID(id+"_"+f.suffix), "drop"+id, "")
		route.ExpectedGeneration = 1
		_, dropped := f.repository.DeleteResourceRoute(t.Context(), route)
		for what, err := range map[string]error{
			"extend": f.extend(id, account), "make permanent": f.patch(id, account, PatchRecord{ExpirySet: true}), "rename": f.patch(id, account, PatchRecord{Name: &name}),
			"access": f.patch(id, account, PatchRecord{AccessMode: &public}), "address": f.patch(id, account, PatchRecord{Subdomain: &label}),
			"pause": f.turn(id, account, DesiredPaused), "resume": f.turn(id, account, DesiredActive), "add a name": added, "remove a route": dropped,
		} {
			if !errors.Is(err, ErrEnded) || !errors.Is(err, ErrTerminalState) {
				t.Errorf("%s: %s = %v, want ErrEnded", id, what, err)
			}
		}
		if id != "removed" {
			listed, err := f.repository.List(workspace.WithInventoryFilters(t.Context(), workspace.InventoryFilters{State: "ended", Q: id + "_" + f.suffix}), account, nil, 10)
			if err != nil || len(listed.Rows) != 1 {
				t.Errorf("%s: %d ended tunnels listed, %v", id, len(listed.Rows), err)
			}
			listed, err = f.repository.List(workspace.WithInventoryFilters(t.Context(), workspace.InventoryFilters{State: StateCurrent, Q: id + "_" + f.suffix}), account, nil, 10)
			if err != nil || len(listed.Rows) != 0 || listed.Counts.Paused+listed.Counts.Live != 0 {
				t.Errorf("%s: %d listed as current, %+v, %v", id, len(listed.Rows), listed.Counts, err)
			}
		}
		revoke("NULL")
		f.state(id, account, DesiredDeleted)
		if err := f.turn(id, account, DesiredActive); !errors.Is(err, ErrTerminalState) || errors.Is(err, ErrEnded) {
			t.Errorf("%s: resuming it deleted = %v", id, err)
		}
	}
}

// An own domain's hostname is free at the end too, for the workspace's next tunnel at once.
func TestEndedTunnelGivesUpItsOwnDomainsOnPostgres(t *testing.T) {
	f := &nameFixture{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	hostname := "ended-" + strings.ReplaceAll(f.suffix, "_", "-") + ".example.test"
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), account, "", hostname)
	bind := func(id string) error {
		key := "dom_" + id + f.suffix
		_, err := f.repository.CreateResourceDomain(t.Context(), DomainRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, AccountID: account, TunnelID: id + "_" + f.suffix,
			DomainID: key, RouteID: newRouteID(id + "_" + f.suffix), Hostname: hostname, MatchType: "exact", ChallengeReference: "dns-challenge://" + key, DNSTarget: "target.example.test",
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: host, ActorType: "host",
			RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: host, Now: f.now})
		return err
	}
	for _, id := range []string{"was", "next"} {
		if err := f.create(id, f.name(id), account, host); err != nil {
			t.Fatal(err)
		}
	}
	if err := bind("was"); err != nil {
		t.Fatal(err)
	}
	if err := bind("next"); !errors.Is(err, ErrDomainConflict) {
		t.Fatalf("a running tunnel's hostname = %v, want ErrDomainConflict", err)
	}
	f.expire("was")
	if err := bind("next"); err != nil {
		t.Fatalf("an ended tunnel's hostname: %v", err)
	}
}

// Removing a machine, alone or in a batch, ends its tunnels in the same transaction: their names and own domains are free then,
// not when the machine's rows go.
func TestRemovedMachineEndsItsTunnelsOnPostgres(t *testing.T) {
	f := &nameFixture{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	next, nextHost := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	for id, remove := range map[string]func(context.Context, *db.Tx, string, string, string) error{
		"alone": func(ctx context.Context, tx *db.Tx, account, machine, _ string) error {
			return db.CleanupMachineMachineTx(ctx, tx, machine, time.Now().UTC())
		},
		"batch": func(ctx context.Context, tx *db.Tx, account, machine, environment string) error {
			return db.DeleteUserMachinesBatchTx(ctx, tx, account, []string{machine}, []string{environment}, time.Now().UTC())
		},
	} {
		account, machine := f.addAccount(t, "gone-"+id)
		name := f.name(id)
		if err := f.create(id, name, account, machine); err != nil {
			t.Fatal(err)
		}
		var environment string
		if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT environment_id FROM paperboat.user_machines WHERE id=$1`, machine).Scan(&environment); err != nil {
			t.Fatal(err)
		}
		if err := f.database.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error { return remove(ctx, tx, account, machine, environment) }); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		f.settle(name)
		f.free(next, name, true)
		if err := f.create("next-"+id, name, next, nextHost); err != nil {
			t.Fatalf("%s: the next owner: %v", id, err)
		}
		var left int
		if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM paperboat.tunnels WHERE id=$1 AND desired_state<>'deleted')+(SELECT count(*) FROM paperboat.tunnel_routes WHERE tunnel_id=$1 AND deleted_at IS NULL)`, id+"_"+f.suffix).Scan(&left); err != nil || left != 0 {
			t.Fatalf("%s: %d rows of its tunnel still stand, %v", id, left, err)
		}
	}
}

// A tunnel renamed to a name somebody else had does not show what the edges refused there before.
func TestRenamedTunnelStartsCleanOnPostgres(t *testing.T) {
	f := &nameFixture{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	other, otherHost := f.addAccount(t, "renames")
	name := f.name("was")
	if err := f.create("was", name, other, otherHost); err != nil {
		t.Fatal(err)
	}
	if err := f.create("mover", f.name("mover"), account, host); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.edge_refusals(hostname,edge_node_id,hour,refused) VALUES($1,'edge',date_trunc('hour',now()),5)`, name)
	f.state("was", other, DesiredDeleted)
	f.settle(name)
	label, _, _ := strings.Cut(name, ".")
	if err := f.patch("mover", account, PatchRecord{Subdomain: &label, AddressPolicy: AddressPolicy{MoveTimeout: time.Minute, Cooldown: time.Minute}}); err != nil {
		t.Fatal(err)
	}
	var owner string
	var refusals int
	if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT (SELECT resource_id FROM paperboat.managed_hostnames WHERE hostname=$1),(SELECT count(*) FROM paperboat.edge_refusals WHERE hostname=$1)`, name).Scan(&owner, &refusals); err != nil || owner != "mover_"+f.suffix || refusals != 0 {
		t.Fatalf("the name is %s's with %d refusals of before, %v", owner, refusals, err)
	}
}
