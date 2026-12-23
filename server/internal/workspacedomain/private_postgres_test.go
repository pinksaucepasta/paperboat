package workspacedomain

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A private domain from the dialog to the workspace's computers: its two records, when it is given out, that it can never carry
// a public name or certificate, and what a lost record, a second one and its removal do.
func TestPrivateDomainLifecycleOnPostgres(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, member, stranger, team := "pd_owner_"+suffix, "pd_member_"+suffix, "pd_stranger_"+suffix, "pd-team-"+suffix[len(suffix)-8:]
	host := "home-" + suffix + ".example.com"
	exec := func(query string, args ...any) error {
		_, err := database.SQL().ExecContext(ctx, query, args...)
		return err
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, []string{owner, member, stranger}))
	must(exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner))
	must(exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, member))

	cfg := Config{ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test", LocalDomain: "boats.example.test", SSHEndings: []string{"boats.example.test"}}
	service := New(database, cfg)
	teamCtx := workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	for _, bad := range []string{"boats.example.test", "x.boats.example.test", "example.test"} { // the names every machine has, and above them
		if _, err := service.Add(teamCtx, owner, owner, bad, PurposePrivate); !errors.Is(err, ErrReserved) {
			t.Fatalf("Add(%q) = %v, want reserved", bad, err)
		}
	}
	if _, err := service.Add(teamCtx, owner, owner, host, "public"); !errors.Is(err, ErrInvalidPurpose) {
		t.Fatalf("unknown purpose = %v", err)
	}
	view, err := service.Add(teamCtx, owner, owner, host, PurposePrivate)
	must(err)
	challenge, _ := tunnelcert.WorkspaceChallengeTarget("team:"+team, host, cfg.ChallengeZone)
	want := []Record{
		{Name: "_paperboat." + host, Type: "CNAME", Value: challenge, Purpose: "verification", Required: true, Status: RecordPending, ObservedValues: []string{}},
		{Name: "*." + host, Type: "A", Value: "127.100.0.1", Purpose: "private_access", Required: true, Status: RecordPending, ObservedValues: []string{}},
	}
	if !reflect.DeepEqual(view.Records, want) || view.Purpose != PurposePrivate || view.Certificate.State != "not_applicable" {
		t.Fatalf("added view = %+v", view)
	}
	if _, err := service.Add(teamCtx, owner, owner, host, PurposeTunnels); !errors.Is(err, ErrOtherPurpose) {
		t.Fatalf("the same domain for tunnels = %v", err)
	}
	var held *PrivateExistsError
	if _, err := service.Add(teamCtx, owner, owner, "second-"+host, PurposePrivate); !errors.As(err, &held) || held.Hostname != host {
		t.Fatalf("a second private domain = %v", err)
	}
	if err := exec(`INSERT INTO paperboat.workspace_domains(id,account_id,owner_team_id,hostname,challenge_reference,purpose,created_by_actor_id) VALUES($1,$2,$3,$4,$5,'private',$2)`,
		"wsd_second"+suffix, owner, team, "second-"+host, "team:"+team); err == nil {
		t.Fatal("the database took a second private domain")
	}

	cname, a, aaaa, wildcardCNAME, broken := "", "", "", "", false
	issuer := &fakeIssuer{}
	worker, err := NewWorker(database, cfg, WorkerConfig{Issuer: issuer, Keys: tunnelcert.ReferenceKeySource{Keys: map[string][]byte{"master/test": make([]byte, 32)}},
		MasterKeyReference: "master/test", OwnerID: "pd-test", Lookup: func(_ context.Context, name string, qtype uint16) ([]string, error) {
			answer := map[uint16]string{dns.TypeA: a, dns.TypeAAAA: aaaa, dns.TypeCNAME: wildcardCNAME}[qtype]
			if name == "_paperboat."+host {
				answer = cname
			} else if broken || !strings.HasSuffix(name, "."+host) {
				return nil, errors.New("resolver unavailable")
			}
			if answer == "" {
				return nil, nil
			}
			return []string{answer}, nil
		}})
	must(err)
	workspaces := workspace.New(database)
	bumps := func() (n int) {
		t.Helper()
		must(database.Pool().QueryRow(ctx, `SELECT coalesce(sum(generation),0) FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic='machine_access'`, member).Scan(&n))
		return n
	}
	// check runs the DNS check and returns what a member's computers are given.
	check := func() (domain string, ready bool) {
		t.Helper()
		_, err := service.Check(teamCtx, owner, view.ID)
		must(err)
		must(runPass(ctx, worker))
		items, err := workspaces.List(ctx, member)
		must(err)
		if len(items) != 2 || items[0].PrivateDomain != "" {
			t.Fatalf("workspaces = %+v", items)
		}
		return items[1].PrivateDomain, items[1].PrivateDomainReady
	}
	if domain, _ := check(); domain != "" {
		t.Fatalf("given out unproven: %q", domain)
	}
	before := bumps()
	cname = challenge
	if domain, ready := check(); domain != host || ready {
		t.Fatalf("proven, no wildcard = %q ready %v", domain, ready)
	}
	if bumps() <= before {
		t.Fatal("the members' computers were not told")
	}
	a = "127.100.0.1"
	if domain, ready := check(); domain != host || !ready {
		t.Fatalf("proven with the wildcard = %q ready %v", domain, ready)
	}
	before = bumps()
	if _, ready := check(); !ready || bumps() != before {
		t.Fatal("an unchanged check told the computers something")
	}
	for name, set := range map[string]*string{"AAAA": &aaaa, "CNAME": &wildcardCNAME} { // each computer refuses these too
		*set = "2001:db8::1"
		if _, ready := check(); ready {
			t.Errorf("ready with a %s beside the address", name)
		}
		*set = ""
	}
	if _, ready := check(); !ready {
		t.Fatal("not ready again")
	}
	broken = true
	if _, ready := check(); !ready {
		t.Fatal("a resolver failure took the names away")
	}
	broken = false

	// What a computer's machine guard is told: only names one label under a verified private domain are looked up.
	asked := 0
	service.lookup = func(_ context.Context, name string, qtype uint16) ([]string, error) {
		asked++
		if broken {
			return nil, errors.New("resolver unavailable")
		}
		if qtype == dns.TypeA {
			if strings.HasPrefix(name, "www.") {
				return []string{"192.0.2.7"}, nil
			}
			return []string{PrivateAddress}, nil
		}
		return nil, nil
	}
	for name, want := range map[string]struct{ here, looked bool }{"laptop." + host: {true, true}, "www." + host: {false, true}, host: {}, "3000.laptop." + host: {}, "laptop.example.com": {}, "*." + host: {}, "": {}} {
		before := asked
		if got, err := service.CheckPrivateName(ctx, name); err != nil || got != want.here {
			t.Errorf("CheckPrivateName(%q) = %v, %v; want %v", name, got, err, want.here)
		}
		if (asked != before) != want.looked {
			t.Errorf("%q was looked up: %v, want %v", name, asked != before, want.looked)
		}
	}
	broken = true
	if _, err := service.CheckPrivateName(ctx, "laptop."+host); err == nil {
		t.Error("a resolver failure was reported as an answer")
	}
	broken = false
	lanes := service.nameChecks
	service.nameChecks = []chan struct{}{make(chan struct{})} // no place is ever free
	soon, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	if _, err := service.CheckPrivateName(soon, "laptop."+host); err == nil {
		t.Error("a check ran although too many are running")
	}
	cancel()
	service.nameChecks = lanes

	// Never public: no certificate order, no tunnel or preview name, no change of purpose.
	if len(issuer.names) != 0 {
		t.Fatalf("a public certificate was ordered for %v", issuer.names)
	}
	machine, tunnel := "mch_pd_"+suffix, "tun_pd_"+suffix
	must(exec(`INSERT INTO paperboat.user_machines(id,user_id,owner_team_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,$1,'linux','amd64','/w','offline','released')`, machine, owner, team))
	must(exec(`INSERT INTO paperboat.tunnels(id,account_id,owner_team_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$3,'t',$4,$5,$6,$2)`, tunnel, owner, team, testutil.EndpointID(tunnel), "https://"+testutil.EndpointLabel(testutil.EndpointID(tunnel))+".example.test", machine))
	must(exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'web','http','managed','m.example.test','http','127.0.0.1:3000',$3,$3)`, "rte_pd_"+suffix, tunnel, owner))
	must(database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := Covering(ctx, tx, owner, teamArg(workspace.Scope{TeamID: team}), "app."+host); !errors.Is(err, ErrNotCovered) {
			t.Errorf("a tunnel name under a private domain = %v", err)
		}
		return nil
	}))
	if err := exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,workspace_domain_id,certificate_state) VALUES($1,$2,$3,$4,$5,'exact','x','t',$6,'issuing')`,
		"dom_pd_"+suffix, owner, tunnel, "rte_pd_"+suffix, "app."+host, view.ID); err == nil || !strings.Contains(err.Error(), "private domain") {
		t.Errorf("the database bound a tunnel to a private domain: %v", err)
	}
	if err := exec(`UPDATE paperboat.workspace_domains SET purpose='tunnels' WHERE id=$1`, view.ID); err == nil {
		t.Error("the database changed a domain's purpose")
	}

	// A lost ownership record: the names stay while it is checked again, and nobody takes the domain meanwhile.
	cname = ""
	if domain, _ := check(); domain != host {
		t.Fatal("one missing answer took the names away")
	}
	if _, err := service.Add(personal, stranger, stranger, host, PurposePrivate); !errors.Is(err, ErrConflict) {
		t.Fatalf("taking a private domain in use = %v", err)
	}
	must(exec(`UPDATE paperboat.workspace_domains SET verification_attempts=7,dns_next_check_at=now()-interval '1 minute' WHERE id=$1`, view.ID))
	must(runPass(ctx, worker))
	if got, err := service.CheckPrivateName(ctx, "laptop."+host); err != nil || got {
		t.Fatalf("a domain that failed for good = %v, %v", got, err)
	}
	if domain, _ := check(); domain != "" { // Check starts over: still unproven, so still not given out
		t.Fatalf("still given out after the check failed for good: %q", domain)
	}
	cname = challenge
	if domain, _ := check(); domain != host {
		t.Fatal("not given out again once proven")
	}
	before = bumps()
	must(service.Remove(teamCtx, owner, view.ID))
	if items, err := workspaces.List(ctx, member); err != nil || items[1].PrivateDomain != "" || bumps() <= before {
		t.Fatalf("after removal: %+v %v", items, err)
	}
}
