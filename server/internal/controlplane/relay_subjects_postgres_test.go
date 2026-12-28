package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/jwks"
)

// relaySubjectsNode is a relay node with one account whose endpoints the observation tests revoke or keep.
type relaySubjectsNode struct {
	t          *testing.T
	store      *db.DB
	service    *EdgeService
	id         string
	epoch      string
	account    string
	generation int64
}

var relaySubjectsCounter atomic.Int64

func newRelaySubjectsNode(t *testing.T, name string) *relaySubjectsNode {
	store := openControlPlaneTestDB(t)
	ctx := t.Context()
	x := fmt.Sprint(time.Now().UnixNano())
	service := NewEdgeService(store, "relay-subjects-test-credential-0123456789")
	service.SetSigner(testMintProvider(t, "k1", "k1"))
	n := &relaySubjectsNode{t: t, store: store, service: service, id: name + "_node_" + x, epoch: name + "_epoch_" + x, account: name + "_acct_" + x, generation: 1}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM peer_network_identities WHERE user_id=$1`, n.account)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM peer_endpoint_certificates WHERE user_id=$1`, n.account)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM control_tunnel_nodes WHERE id=$1`, n.id)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM users WHERE id=$1`, n.account)
	})
	n.exec(ctx, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, n.account)
	now := time.Now().UTC()
	n.exec(ctx, `INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,last_heartbeat_at,node_generation,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at) VALUES($1,'default','v1',$2,'relay.example.test',443,444,'ready',true,$3,1,'hel','hel-a',ARRAY['relay'],ARRAY['derp_quic'],0,$3,$4)`, n.id, n.epoch, now, now.Add(time.Hour))
	return n
}

func (n *relaySubjectsNode) exec(ctx context.Context, query string, args ...any) {
	n.t.Helper()
	if _, err := n.store.SQL().ExecContext(ctx, query, args...); err != nil {
		n.t.Fatal(err)
	}
}

func (n *relaySubjectsNode) count(query string, args ...any) int {
	n.t.Helper()
	var c int
	if err := n.store.SQL().QueryRowContext(n.t.Context(), query, args...).Scan(&c); err != nil {
		n.t.Fatal(err)
	}
	return c
}

// identity registers an eligible CLI endpoint: floor is its relay revocation generation, config its configuration generation.
func (n *relaySubjectsNode) identity(endpoint string, floor, config int64) {
	n.t.Helper()
	fingerprint := sha256.Sum256([]byte(endpoint))
	index := relaySubjectsCounter.Add(1)
	n.exec(n.t.Context(), `INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key) VALUES($1,$2,$3,'cli',1,$4,$5,$6,now()-interval '1 minute',now()+interval '1 day','key',$6)`, fingerprint[:], n.account, endpoint, index, make([]byte, 200), make([]byte, 32))
	n.exec(n.t.Context(), `INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,relay_revocation_generation,config_generation,created_at,updated_at) VALUES($1,$2,'cli',NULL,1,0,1,$3,$3,$4::inet,$5,$6,now(),now())`, n.account, endpoint, fingerprint[:], fmt.Sprintf("fd7a:115c:a1f0::%x", index), floor, config)
}

// members are the endpoints as a digest relay sends them: membership only.
func (n *relaySubjectsNode) members(endpoints ...string) []relaySubject {
	out := make([]relaySubject, 0, len(endpoints))
	for _, endpoint := range endpoints {
		out = append(out, relaySubject{AccountID: n.account, EndpointID: endpoint})
	}
	return out
}

// generations are the endpoints as a relay without subjects_digest sends them: each with its grant generation 1.
func (n *relaySubjectsNode) generations(endpoints ...string) []relaySubject {
	out := n.members(endpoints...)
	for i := range out {
		out[i].Generation = 1
	}
	return out
}

// observe sends a full observation (subjects, digest) or a digest-only one (nil subjects) for the node's current generation.
func (n *relaySubjectsNode) observe(subjects []relaySubject, digest string) (relayNodeLeaseDocument, error) {
	return n.service.ObserveRelayNode(n.t.Context(), relayNodeObservation{NodeID: n.id, Generation: n.generation, ProcessEpoch: n.epoch, Ready: true, Subjects: subjects, SubjectsDigest: digest})
}

func (n *relaySubjectsNode) mustObserve(subjects []relaySubject, digest string) relayNodeLeaseDocument {
	n.t.Helper()
	out, err := n.observe(subjects, digest)
	if err != nil {
		n.t.Fatalf("observation failed: %v", err)
	}
	return out
}

func relaySubjectsDigestOf(t *testing.T, subjects []relaySubject) string {
	t.Helper()
	set, err := newRelaySubjectSet(subjects)
	if err != nil {
		t.Fatal(err)
	}
	return set.digest
}

// floors maps each revoked endpoint to its min_generation (digest relays) or generation (older relays).
func floors(list []relayRevocation) map[string]int64 {
	out := map[string]int64{}
	for _, r := range list {
		out[r.EndpointID] = max(r.MinGeneration, r.Generation)
	}
	return out
}

// A stored membership answers digest-only observations with the same revocations as the full list, and those
// revocations follow the identities' live floors. A member with no identity is cut at the largest generation.
func TestRelaySubjectsStoredListServesDigestOnlyObservationPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_store")
	n.identity("ep_revoked", 5, 5)
	n.identity("ep_kept", 1, 1)
	list := n.members("ep_kept", "ep_missing", "ep_revoked")
	digest := relaySubjectsDigestOf(t, list)

	full := n.mustObserve(list, digest)
	if full.SubjectsRequired {
		t.Fatal("a full list with its digest asked for the list")
	}
	want := map[string]int64{"ep_revoked": 5, "ep_missing": math.MaxInt64}
	if got := floors(full.Revocations); len(got) != len(want) || got["ep_revoked"] != 5 || got["ep_missing"] != math.MaxInt64 {
		t.Fatalf("full list revocations = %v, want %v", got, want)
	}
	digestOnly := n.mustObserve(nil, digest)
	if digestOnly.SubjectsRequired || len(digestOnly.Revocations) != len(full.Revocations) {
		t.Fatalf("digest-only observation = %+v, want the full list's revocations", digestOnly)
	}
	for i := range full.Revocations {
		if full.Revocations[i] != digestOnly.Revocations[i] {
			t.Fatalf("digest-only revocation %d = %+v, want %+v", i, digestOnly.Revocations[i], full.Revocations[i])
		}
	}

	// The stored membership names endpoints; floors are read live on every observation.
	n.exec(t.Context(), `UPDATE paperboat.peer_network_identities SET relay_revocation_generation=7 WHERE user_id=$1 AND endpoint_id='ep_kept'`, n.account)
	live := floors(n.mustObserve(nil, digest).Revocations)
	if live["ep_kept"] != 7 || live["ep_revoked"] != 5 || live["ep_missing"] != math.MaxInt64 {
		t.Fatalf("digest-only revocations after a floor change = %v", live)
	}
}

// A digest relay sees min_generation and no generation in each revocation entry; an older relay sees generation only.
func TestRelaySubjectsLeaseShapesPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_shape")
	n.identity("ep_revoked", 5, 5)
	digestLease, err := n.observe(n.members("ep_revoked"), relaySubjectsDigestOf(t, n.members("ep_revoked")))
	if err != nil {
		t.Fatal(err)
	}
	digestJSON, _ := json.Marshal(digestLease)
	if !strings.Contains(string(digestJSON), `"revocations":[{"account_id":"`+n.account+`","endpoint_id":"ep_revoked","min_generation":5}]`) {
		t.Fatalf("digest relay lease = %s, want one min_generation entry", digestJSON)
	}
	olderLease, err := n.observe(n.generations("ep_revoked"), "")
	if err != nil {
		t.Fatal(err)
	}
	olderJSON, _ := json.Marshal(olderLease)
	if !strings.Contains(string(olderJSON), `"revocations":[{"account_id":"`+n.account+`","endpoint_id":"ep_revoked","generation":5}]`) || strings.Contains(string(olderJSON), "subjects_required") {
		t.Fatalf("older relay lease = %s, want one generation entry and no subjects_required", olderJSON)
	}
	if got := n.count(`SELECT count(*) FROM paperboat.relay_subject_sets WHERE node_id=$1`, n.id); got != 1 {
		t.Fatalf("stored lists = %d, want the digest relay's one", got)
	}
}

// Who leaves a team without an open session still has a relay grant that pairs with the team's machines: both lease
// answers revoke it. Who stays keeps theirs.
func TestRelaySubjectsDropTheGrantsOfARemovedMemberPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_left")
	left, stays, team := n.account, n.account+"_stays", "rl-"+fmt.Sprint(time.Now().UnixNano())
	n.exec(t.Context(), `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, stays)
	n.exec(t.Context(), `INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, stays)
	n.exec(t.Context(), `INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, left, stays)
	n.identity("ep_left", 1, 40)
	n.account = stays
	n.identity("ep_stays", 1, 40)
	n.account = left
	members := []relaySubject{{AccountID: left, EndpointID: "ep_left"}, {AccountID: stays, EndpointID: "ep_stays"}}
	held := []relaySubject{{AccountID: left, EndpointID: "ep_left", Generation: 40}, {AccountID: stays, EndpointID: "ep_stays", Generation: 40}}
	check := func(when string, want map[string]int64) {
		t.Helper()
		digest := n.mustObserve(members, relaySubjectsDigestOf(t, members))
		older := n.mustObserve(held, "")
		if got := floors(digest.Revocations); !maps.Equal(got, want) {
			t.Fatalf("%s a digest relay is told %v, want %v", when, got, want)
		}
		if got := floors(older.Revocations); !maps.Equal(got, want) {
			t.Fatalf("%s a relay that sends generations is told %v, want %v", when, got, want)
		}
	}
	check("before the removal", map[string]int64{})
	for range 2 { // removing somebody who is gone cuts nothing again
		if err := n.store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, team); err != nil {
				return err
			}
			return teams.RemoveMemberTx(ctx, tx, team, left)
		}); err != nil {
			t.Fatal(err)
		}
		check("after the removal", map[string]int64{"ep_left": 41})
	}
}

// A login whose relay grant depends on a team loses it with the team, although it asks for no new configuration: at once
// when the team ends or changes its sign-on rules, half an hour after a sign-in or the team's plan merely ran out. Nothing is written to
// the login, so what comes back is accepted again. A login without the team, or in another one, keeps its grant.
func TestRelaySubjectsDropTheGrantsOfALostTeamPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_team")
	x := fmt.Sprint(time.Now().UnixNano())
	team, other, owner, operator, token := "rt-"+x, "ro-"+x, n.account+"_owner", fmt.Sprintf("opr_%032x", time.Now().UnixNano()), "rtok_"+x
	exec := func(query string, args ...any) { t.Helper(); n.exec(context.Background(), query, args...) }
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@example.test','unused test login','active','admin')`, operator)
	for _, id := range []string{team, other} {
		exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, id, owner)
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, id, owner, n.account)
	}
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,period_start,period_end) SELECT 'bw_'||id,id,'active',now()-interval '2 hours',now()+interval '1 day' FROM unnest($1::text[]) id`, []string{team, other})
	exec(`INSERT INTO paperboat.api_tokens(id,account_id,name,secret_hash,expires_at) VALUES($1,$2,'ci',sha256(convert_to($1,'UTF8')),now()+interval '1 day')`, token, n.account)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,api_token_id) VALUES($1,$2,'client','l','desktop','test',ARRAY['machines:connect'],'active',now(),now(),$3)`, "ep_token"+x, n.account, token)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.cli_client_sessions WHERE user_id=$1`, `DELETE FROM paperboat.api_tokens WHERE account_id=$1`} {
			_, _ = n.store.SQL().ExecContext(context.Background(), q, n.account)
		}
		_, _ = n.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id=ANY($1)`, []string{team, other})
		_, _ = n.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, operator)
	})
	member := n.account
	members, held := []relaySubject{}, []relaySubject{}
	add := func(account, endpoint string, teams ...string) {
		n.account = account
		n.identity(endpoint, 1, 40)
		n.account = member
		exec(`UPDATE paperboat.peer_network_identities SET relay_teams=$3 WHERE user_id=$1 AND endpoint_id=$2`, account, endpoint, append([]string{}, teams...))
		members = append(members, relaySubject{AccountID: account, EndpointID: endpoint})
		held = append(held, relaySubject{AccountID: account, EndpointID: endpoint, Generation: 40})
	}
	add(member, "ep_both"+x, team, other)
	add(member, "ep_none"+x)
	add(member, "ep_other"+x, other)
	add(member, "ep_team"+x, team)
	add(member, "ep_token"+x, team)
	add(owner, "ep_owner"+x, team)
	set := func(query string) func() { return func() { t.Helper(); exec(query, team, member) } }
	sso := func(session, age string) func() {
		return func() {
			exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=$2::int WHERE team_id=$1`, team, session)
			exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-$3::interval WHERE team_id=$1 AND account_id=$2`, team, member, age)
		}
	}
	planEnds := func(in string) func() {
		return func() {
			exec(`UPDATE paperboat.billing_workspaces SET state='active',period_end=now()+$2::interval WHERE team_id=$1`, team, in)
		}
	}
	suspend := func(on bool) func() {
		return func() {
			t.Helper()
			if err := n.store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
				var generation int64
				if err := tx.QueryRow(ctx, `SELECT generation FROM teams WHERE team_id=$1`, team).Scan(&generation); err != nil {
					return err
				}
				_, err := teams.SetOperatorSuspensionTx(ctx, tx, operator, team, on, generation)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	signedIn, everybody := []string{"ep_both", "ep_team"}, []string{"ep_both", "ep_team", "ep_token", "ep_owner"}
	for _, step := range []struct {
		name string
		do   func()
		lost []string
	}{
		{"both teams stand", func() {}, nil},
		{"suspended", suspend(true), everybody},
		{"resumed", suspend(false), nil},
		{"sign-on required, never signed in", set(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1 AND $2::text IS NOT NULL`), signedIn},
		{"signed in", sso("3600", "10 minutes"), nil},
		{"sign-in ran out 29 minutes ago", sso("3600", "89 minutes"), nil},
		{"sign-in ran out 31 minutes ago", sso("3600", "91 minutes"), signedIn},
		{"exempted", set(`UPDATE paperboat.team_members SET sso_exempt=true WHERE team_id=$1 AND account_id=$2`), nil},
		{"exemption removed", set(`UPDATE paperboat.team_members SET sso_exempt=false WHERE team_id=$1 AND account_id=$2`), signedIn},
		{"signed in again", sso("3600", "0"), nil},
		{"session shortened", sso("60", "40 minutes"), signedIn},
		{"sign-on not required", set(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1 AND $2::text IS NOT NULL`), nil},
		{"no member any more", set(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`), []string{"ep_both", "ep_team", "ep_token"}},
		{"member again", set(`UPDATE paperboat.team_members SET active=true WHERE team_id=$1 AND account_id=$2`), nil},
		{"plan ran out 29 minutes ago", planEnds("-29 minutes"), nil},
		{"plan ran out 31 minutes ago", planEnds("-31 minutes"), everybody},
		{"paid again", planEnds("1 day"), nil},
		{"payment failed, in its grace period", set(`UPDATE paperboat.billing_workspaces SET state='past_due',period_end=now()-interval '1 hour',renewal_grace_until=now()+interval '1 day' WHERE team_id=$1 AND $2::text IS NOT NULL`), nil},
		{"plan cancelled", set(`UPDATE paperboat.billing_workspaces SET state='canceled' WHERE team_id=$1 AND $2::text IS NOT NULL`), everybody},
		{"subscribed again", planEnds("1 day"), nil},
		{"deleted", func() {
			if err := n.store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
				if err := teams.LockFor(ctx, tx, team); err != nil {
					return err
				}
				return teams.DeleteTeamTx(ctx, tx, team)
			}); err != nil {
				t.Fatal(err)
			}
		}, everybody},
	} {
		step.do()
		want := map[string]int64{}
		for _, endpoint := range step.lost {
			want[endpoint+x] = 41
		}
		if got := floors(n.mustObserve(members, relaySubjectsDigestOf(t, members)).Revocations); !maps.Equal(got, want) {
			t.Errorf("%s: a digest relay is told %v, want %v", step.name, got, want)
		}
		if got := floors(n.mustObserve(held, "").Revocations); !maps.Equal(got, want) {
			t.Errorf("%s: a relay that sends generations is told %v, want %v", step.name, got, want)
		}
	}
}

// Grant generations change on every peer-network refresh while membership stays: the stored list keeps its digest
// and is not rewritten, and digest-only observations keep using it.
func TestRelaySubjectsSteadyMembershipKeepsStoredSetPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_steady")
	n.identity("ep_a", 0, 1)
	n.identity("ep_b", 0, 1)
	list := n.members("ep_a", "ep_b")
	digest := relaySubjectsDigestOf(t, list)
	n.mustObserve(list, digest)
	var storedAt time.Time
	if err := n.store.SQL().QueryRowContext(t.Context(), `SELECT stored_at FROM paperboat.relay_subject_sets WHERE node_id=$1`, n.id).Scan(&storedAt); err != nil {
		t.Fatal(err)
	}

	n.exec(t.Context(), `UPDATE paperboat.peer_network_identities SET config_generation=config_generation+3 WHERE user_id=$1`, n.account)
	time.Sleep(10 * time.Millisecond)
	again := n.mustObserve(list, digest)
	if again.SubjectsRequired {
		t.Fatal("unchanged membership asked for the list")
	}
	if digestOnly := n.mustObserve(nil, digest); digestOnly.SubjectsRequired {
		t.Fatal("digest-only observation after a generation refresh asked for the list")
	}
	var after time.Time
	if err := n.store.SQL().QueryRowContext(t.Context(), `SELECT stored_at FROM paperboat.relay_subject_sets WHERE node_id=$1`, n.id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !after.Equal(storedAt) {
		t.Fatalf("stored set was rewritten at %v (stored %v)", after, storedAt)
	}
}

// Without a stored list that matches the digest, the server asks for the full list and computes nothing.
func TestRelaySubjectsUnknownOrChangedDigestAsksForListPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_ask")
	n.identity("ep_revoked", 5, 5)
	list := n.members("ep_revoked", "ep_missing")
	digest := relaySubjectsDigestOf(t, list)

	asked := n.mustObserve(nil, digest)
	if !asked.SubjectsRequired || len(asked.Revocations) != 0 {
		t.Fatalf("unknown digest answered %+v, want subjects_required with no revocations", asked)
	}
	if got := n.count(`SELECT count(*) FROM paperboat.relay_subject_sets WHERE node_id=$1`, n.id); got != 0 {
		t.Fatalf("a digest-only observation stored %d lists", got)
	}

	n.mustObserve(list, digest)
	other := relaySubjectsDigestOf(t, n.members("ep_other"))
	changed := n.mustObserve(nil, other)
	if !changed.SubjectsRequired || len(changed.Revocations) != 0 {
		t.Fatalf("changed digest answered %+v, want subjects_required with no revocations", changed)
	}
	if got := n.count(`SELECT count(*) FROM paperboat.relay_subject_sets WHERE node_id=$1 AND digest=$2`, n.id, digest); got != 1 {
		t.Fatalf("the stored list was replaced by a digest-only observation (%d matches)", got)
	}

	// A full list that does not hash to its digest is an invalid request and changes nothing.
	if _, err := n.observe(n.members("ep_other"), digest); !errors.Is(err, ErrInvalidUsageReport) {
		t.Fatalf("mismatched digest error = %v, want invalid usage", err)
	}
	if got := n.count(`SELECT count(*) FROM paperboat.relay_subject_sets WHERE node_id=$1 AND digest=$2`, n.id, digest); got != 1 {
		t.Fatalf("a mismatched observation changed the stored list (%d matches)", got)
	}
}

// A digest relay that sends grant generations is refused: its membership carries none.
func TestRelaySubjectsDigestRelayRejectsGenerationsPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_gen_reject")
	list := n.generations("ep_a")
	if _, err := n.observe(list, relaySubjectsDigestOf(t, n.members("ep_a"))); !errors.Is(err, ErrInvalidUsageReport) {
		t.Fatalf("digest relay with generations error = %v, want invalid usage", err)
	}
}

// Storing a list for a new generation or epoch drops the lists of the earlier ones.
func TestRelaySubjectsStoredListFollowsNodeGenerationPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_gen")
	n.identity("ep_revoked", 5, 5)
	list := n.members("ep_revoked")
	digest := relaySubjectsDigestOf(t, list)
	n.mustObserve(list, digest)

	n.exec(t.Context(), `UPDATE paperboat.control_tunnel_nodes SET node_generation=2,process_epoch=$2 WHERE id=$1`, n.id, n.epoch+"_2")
	n.generation, n.epoch = 2, n.epoch+"_2"
	if got := n.mustObserve(nil, digest); !got.SubjectsRequired {
		t.Fatalf("a new generation used the previous generation's list: %+v", got)
	}
	n.mustObserve(list, digest)
	if got := n.count(`SELECT count(*) FROM paperboat.relay_subject_sets WHERE node_id=$1 AND process_epoch=$2 AND node_generation=2`, n.id, n.epoch); got != 1 {
		t.Fatalf("the new generation's list is not stored (%d rows)", got)
	}
	if got := n.count(`SELECT count(*) FROM paperboat.relay_subject_sets WHERE node_id=$1`, n.id); got != 1 {
		t.Fatalf("the node keeps %d lists, want one", got)
	}
}

// An account the node's pool no longer admits is cut above every grant minted for it, even with floor 0.
func TestRelaySubjectsIneligibleAccountIsCutAboveItsGrantsPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_pool")
	n.identity("ep_a", 0, 4)
	// A grant can carry the relay revocation generation, which may exceed the configuration generation
	// (the relay lifecycle test's grant was at 3 with configuration generation 1): the cut is above both.
	n.identity("ep_b", 7, 4)
	n.exec(t.Context(), `UPDATE control_tunnel_nodes SET allowed_account_ids=ARRAY['someone_else'] WHERE id=$1`, n.id)
	got := floors(n.mustObserve(n.members("ep_a", "ep_b"), relaySubjectsDigestOf(t, n.members("ep_a", "ep_b"))).Revocations)
	if got["ep_a"] != 5 || got["ep_b"] != 8 {
		t.Fatalf("ineligible endpoints cut at %d and %d, want 5 and 8 (the higher of configuration and revocation generation, + 1)", got["ep_a"], got["ep_b"])
	}
}

// relay_eligible_subjects_v1 answers a relay's whole membership; node_pool_eligible is the definition for one account.
func TestRelayEligibleAccountsAgreeWithTheRowCheckPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_set")
	ctx := t.Context()
	t.Cleanup(func() {
		_, _ = n.store.SQL().ExecContext(context.Background(), `DELETE FROM selfhost_pool_policies WHERE scope_id=$1`, n.account)
		_, _ = n.store.SQL().ExecContext(context.Background(), `DELETE FROM selfhost_installations WHERE node_id=$1`, n.id)
	})
	agree := func(stage string, want bool) {
		t.Helper()
		var one, set bool
		if err := n.store.SQL().QueryRowContext(ctx, `SELECT paperboat.node_pool_eligible($1,$2,'relay'),$2 IN (SELECT account_id FROM paperboat.relay_eligible_subjects_v1($1,ARRAY[$2,$2,'nobody'],ARRAY['a','b','c']))`, n.id, n.account).Scan(&one, &set); err != nil {
			t.Fatal(err)
		}
		if one != want || set != want {
			t.Errorf("%s: the row check says %v, the set %v, want %v", stage, one, set, want)
		}
	}
	agree("shared relay", true)
	n.exec(ctx, `UPDATE control_tunnel_nodes SET allowed_account_ids=ARRAY['someone_else'] WHERE id=$1`, n.id)
	agree("relay of other accounts", false)
	n.exec(ctx, `UPDATE control_tunnel_nodes SET allowed_account_ids=ARRAY[$2::text] WHERE id=$1`, n.id, n.account)
	agree("relay of this account", true)
	n.exec(ctx, `UPDATE control_tunnel_nodes SET allowed_account_ids=NULL,tls_spki_sha256=decode(repeat('ab',32),'hex') WHERE id=$1`, n.id)
	n.exec(ctx, `INSERT INTO selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'relay','self-hosted-only',ARRAY[$2::text])`, n.account, n.id)
	agree("account that uses only its own relays", false)
	n.exec(ctx, `INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),sha256(convert_to($1::text,'UTF8')),'encrypted','relay fixture','relay','account',$2,$1,true)`, n.id, n.account)
	agree("the account's own relay", true)
	n.exec(ctx, `UPDATE selfhost_installations SET scope_id='someone_else' WHERE node_id=$1`, n.id)
	agree("another account's relay", false)
	n.exec(ctx, `DELETE FROM selfhost_pool_policies WHERE scope_id=$1`, n.account)
	agree("another account's relay, no pool policy", false)
}

// A full list of 4,096 members is revoked by one query, with the result the per-member rule gives: a member with
// no identity is cut at the largest generation, a floor above the first generation at the floor, and a floor of
// one (or none) is not listed.
func TestRelaySubjectsFullListOf4096RevokesInOneQueryPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_4096")
	const total = 4096
	ctx := t.Context()
	// Endpoints 1..4096: i%3==0 has no identity, i%3==1 has floor 5, i%3==2 has floor 1 (kept).
	n.exec(ctx, `INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
SELECT sha256(convert_to('endpoint_'||lpad(i::text,4,'0'),'UTF8')),$1,'endpoint_'||lpad(i::text,4,'0'),'cli',1,i,decode(repeat('00',200),'hex'),decode(repeat('00',32),'hex'),now()-interval '1 minute',now()+interval '1 day','key',decode(repeat('00',32),'hex')
FROM generate_series(1,$2::int) i WHERE i%3<>0`, n.account, total)
	n.exec(ctx, `INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,relay_revocation_generation,created_at,updated_at)
SELECT $1,'endpoint_'||lpad(i::text,4,'0'),'cli',NULL,1,0,1,sha256(convert_to('endpoint_'||lpad(i::text,4,'0'),'UTF8')),sha256(convert_to('endpoint_'||lpad(i::text,4,'0'),'UTF8')),('fd7a:115c:a1f1::'||to_hex(i))::inet,CASE i%3 WHEN 1 THEN 5 ELSE 1 END,now(),now()
FROM generate_series(1,$2::int) i WHERE i%3<>0`, n.account, total)

	list := make([]relaySubject, 0, total)
	want := map[string]int64{}
	for i := 1; i <= total; i++ {
		endpoint := fmt.Sprintf("endpoint_%04d", i)
		list = append(list, relaySubject{AccountID: n.account, EndpointID: endpoint})
		switch i % 3 {
		case 0:
			want[endpoint] = math.MaxInt64
		case 1:
			want[endpoint] = 5
		}
	}
	set, err := newRelaySubjectSet(list)
	if err != nil {
		t.Fatal(err)
	}
	revoked, queries := relaySetRevocations(t, n, set)
	if queries != 1 {
		t.Fatalf("revocations took %d queries, want one set query", queries)
	}
	got := floors(revoked)
	if len(got) != len(want) {
		t.Fatalf("revoked %d members, want %d", len(got), len(want))
	}
	for endpoint, floor := range want {
		if got[endpoint] != floor {
			t.Fatalf("%s cut at %d, want %d", endpoint, got[endpoint], floor)
		}
	}
	// The same list through the observe path, digest-only afterwards, gives the same revocations.
	if digestOnly := floors(n.mustObserve(list, set.digest).Revocations); len(digestOnly) != len(want) {
		t.Fatalf("full observation revoked %d members, want %d", len(digestOnly), len(want))
	}
}

// relaySetRevocations runs one revocation pass in its own transaction, which ends before any observation
// needs a connection of its own, and reports how many statements the pass issued.
func relaySetRevocations(t *testing.T, n *relaySubjectsNode, set relaySubjectSet) ([]relayRevocation, int) {
	t.Helper()
	ctx := t.Context()
	tx, err := n.store.SQL().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	counter := &countingQueryer{tx: tx}
	revoked, err := relayMinGenerations(ctx, counter, n.id, set)
	if err != nil {
		t.Fatal(err)
	}
	return revoked, counter.queries
}

// countingQueryer counts the statements a revocation pass issues.
type countingQueryer struct {
	tx      *sql.Tx
	queries int
}

func (c *countingQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.queries++
	return c.tx.QueryContext(ctx, query, args...)
}

// A full membership of 4,096 endpoints with long identifiers is larger than the general edge document limit;
// the observe route must still accept it.
func TestRelaySubjectsObservationBodyCarriesFullListPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_body")
	list := make([]relaySubject, 0, 4096)
	for i := range 4096 {
		endpoint := strings.Repeat("e", 230) + fmt.Sprintf("%04d", i)
		list = append(list, relaySubject{AccountID: n.account, EndpointID: endpoint})
	}
	body, err := json.Marshal(relayNodeObservation{NodeID: n.id, Generation: 1, ProcessEpoch: n.epoch, Ready: true, Subjects: list, SubjectsDigest: relaySubjectsDigestOf(t, list)})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= maxEdgeDocument {
		t.Fatalf("test body is %d bytes, want more than the general limit %d", len(body), maxEdgeDocument)
	}
	observe := func(boundNode string) *httptest.ResponseRecorder {
		n.service.SetNodeCredentials(scopedNodeCredential{node: boundNode})
		req := httptest.NewRequest(http.MethodPost, "/v1/relay/nodes/observe", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer node-secret")
		rec := httptest.NewRecorder()
		n.service.Handler().ServeHTTP(rec, req)
		return rec
	}
	if denied := observe("other_relay"); denied.Code != http.StatusUnauthorized {
		t.Fatalf("observation with a foreign credential = %d, want 401", denied.Code)
	}
	rec := observe(n.id)
	if rec.Code != http.StatusOK {
		t.Fatalf("observe status = %d: %s", rec.Code, rec.Body.String())
	}
	var lease relayNodeLeaseDocument
	if err := json.Unmarshal(rec.Body.Bytes(), &lease); err != nil {
		t.Fatal(err)
	}
	if len(lease.Revocations) != len(list) {
		t.Fatalf("revocations = %d, want %d (no identity rows)", len(lease.Revocations), len(list))
	}
	want, err := n.service.TrustKeys(t.Context())
	if err != nil || string(lease.JWKS) != string(want) {
		t.Fatalf("lease trust document = %s, want %s (%v)", lease.JWKS, want, err)
	}
}

// Observations are counted by the shape they carried: a full list (including older relays), a digest answered from
// the stored list, or a digest that asked for the list.
func TestRelaySubjectsObservationsCountedByShapePostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_count")
	metrics := telemetry.NewMetrics()
	n.service.SetRelayMetrics(metrics)
	list := n.members("ep_a")
	digest := relaySubjectsDigestOf(t, list)
	n.mustObserve(list, digest)
	n.mustObserve(nil, digest)
	n.mustObserve(nil, relaySubjectsDigestOf(t, n.members("ep_other")))
	n.mustObserve(n.generations("ep_a"), "")

	want := map[string]uint64{"full": 2, "digest_only": 1, "required": 1}
	got := map[string]uint64{}
	for _, sample := range metrics.Snapshot() {
		if sample.Name != telemetry.MetricRelaySubjectObservations {
			continue
		}
		for _, label := range sample.Labels {
			if label.Name == "shape" {
				got[label.Value] = sample.Value
			}
		}
	}
	for shape, value := range want {
		if got[shape] != value {
			t.Fatalf("observations counted = %v, want %v", got, want)
		}
	}
}

// trustWithdrawn lists the withdrawn_key_ids of a served trust document and the keys a client keeps.
func trustWithdrawn(t *testing.T, raw []byte) []string {
	t.Helper()
	var document struct {
		Withdrawn []string `json:"withdrawn_key_ids"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("trust document %s: %v", raw, err)
	}
	return document.Withdrawn
}

// An operator's signing-key revocation reaches relays and edges through the one trust document: the relay
// lease (start and observe) and /v1/trust/jwks all name the revoked kid, and a client then trusts only the other key.
func TestRevokedSigningKeyReachesRelayTrustPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_revoked_key")
	ctx := t.Context()
	n.service.SetSigner(testMintProvider(t, "k2", "k1", "k2"))
	n.exec(ctx, `UPDATE control_tunnel_nodes SET transports=ARRAY['derp_quic','derp_wss'] WHERE id=$1`, n.id)
	operator := "opr_" + n.account
	n.exec(ctx, `INSERT INTO operator_accounts (id,email,password_hash,role) VALUES ($1,$1||'@example.test','unused-test-password-hash','admin')`, operator)
	t.Cleanup(func() {
		_, _ = n.store.SQL().ExecContext(context.Background(), `DELETE FROM control_signing_key_revocations WHERE key_id='k1'`)
		_, _ = n.store.SQL().ExecContext(context.Background(), `DELETE FROM control_signing_key_revocation_operations WHERE operation_key=$1`, "revoke-"+n.id)
		_, _ = n.store.SQL().ExecContext(context.Background(), `DELETE FROM operator_accounts WHERE id=$1`, operator)
	})
	served := func() map[string][]byte {
		n.t.Helper()
		out := map[string][]byte{}
		do := func(name, path string, body any, handler func(http.ResponseWriter, *http.Request)) {
			raw, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler(rec, req)
			if rec.Code != http.StatusOK {
				n.t.Fatalf("%s status = %d: %s", name, rec.Code, rec.Body.String())
			}
			if name == "jwks" {
				out[name] = rec.Body.Bytes()
				return
			}
			var lease relayNodeLeaseDocument
			if err := json.Unmarshal(rec.Body.Bytes(), &lease); err != nil {
				n.t.Fatal(err)
			}
			out[name] = lease.JWKS
		}
		do("observe", "/v1/relay/nodes/observe", relayNodeObservation{NodeID: n.id, Generation: n.generation, ProcessEpoch: n.epoch, Ready: true}, n.service.handleRelayObserve)
		do("jwks", "/v1/trust/jwks", nil, n.service.handleJWKS)
		return out
	}
	// Other tests of the package may have revoked keys of their own; only k1 is this test's.
	before := trustWithdrawn(t, served()["jwks"])
	if slices.Contains(before, "k1") {
		t.Fatalf("k1 withdrawn before the revocation: %v", before)
	}
	if err := n.service.RevokeSigningKey(ctx, operator, "revoke-"+n.id, "k1", "compromise", time.Now()); err != nil {
		t.Fatal(err)
	}
	for name, raw := range served() {
		if w := trustWithdrawn(t, raw); !slices.Equal(w, slices.Sorted(slices.Values(append(slices.Clone(before), "k1")))) {
			t.Fatalf("%s withdrawn_key_ids = %v, want %v plus k1: %s", name, w, before, raw)
		}
		keys, err := new(jwks.Trust).Apply(raw)
		if err != nil || len(keys) != 1 || keys["k2"] == nil {
			t.Fatalf("%s: a client keeps %v (%v), want only k2", name, keys, err)
		}
	}
	// A self-host enrollment claim carries the same document.
	claimKeys, _, err := n.service.TrustDocuments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if w := trustWithdrawn(t, claimKeys); !slices.Contains(w, "k1") {
		t.Fatalf("claim trust document withdrawn_key_ids = %v, want k1: %s", w, claimKeys)
	}
}

// A starting relay is answered with the current trust document, so it never trusts a stale startup file.
func TestRelayStartAnswersTrustDocumentPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_start_trust")
	ctx := t.Context()
	n.exec(ctx, `UPDATE control_tunnel_nodes SET transports=ARRAY['derp_quic','derp_wss'] WHERE id=$1`, n.id)
	raw, _ := json.Marshal(relayNodeStart{NodeID: n.id, ExpectedGeneration: n.generation, ProcessEpoch: n.epoch + "-next"})
	req := httptest.NewRequest(http.MethodPost, "/v1/relay/nodes/start", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	n.service.handleRelayStart(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("start status = %d: %s", rec.Code, rec.Body.String())
	}
	var lease relayNodeLeaseDocument
	if err := json.Unmarshal(rec.Body.Bytes(), &lease); err != nil {
		t.Fatal(err)
	}
	want, err := n.service.TrustKeys(t.Context())
	if err != nil || string(lease.JWKS) != string(want) {
		t.Fatalf("start trust document = %s, want %s (%v)", lease.JWKS, want, err)
	}
}

// A relay observation whose node row changes while it waits for the row lock (a relay restart or a second server
// during a rollout) loses PostgreSQL's repeatable-read check with 40001. The server replays it: the relay gets 200,
// never 503 control_unavailable (2026-11-12 rollback of release 2026.11.12.12).
func TestRelayObservationReplaysConcurrentUpdateConflictPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_conflict")
	ctx := t.Context()
	blocker, err := n.store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var blockerPID int
	if err := blocker.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.ExecContext(ctx, `UPDATE control_tunnel_nodes SET updated_at=now() WHERE id=$1`, n.id); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(relayNodeObservation{NodeID: n.id, Generation: n.generation, ProcessEpoch: n.epoch, Ready: true, Subjects: []relaySubject{}, SubjectsDigest: relaySubjectsDigestOf(t, []relaySubject{})})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/relay/nodes/observe", bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); n.service.handleRelayObserve(rec, req) }()
	deadline := time.Now().Add(10 * time.Second)
	for n.count(`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, blockerPID) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("observation never waited for the locked node row")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	<-done
	if rec.Code != http.StatusOK {
		t.Fatalf("observe status = %d, want 200 after replaying the conflict: %s", rec.Code, rec.Body.String())
	}
}

// A relay whose remembered generation differs from the node's (its state file was lost or restored)
// stays fenced while another process holds a live lease and adopts the node's generation once none
// does; a node serving only one relay transport still starts.
func TestRelayStartAdoptsGenerationWithoutLiveHolderPostgres(t *testing.T) {
	n := newRelaySubjectsNode(t, "relay_adopt")
	ctx := t.Context()
	n.exec(ctx, `UPDATE control_tunnel_nodes SET transports=ARRAY['derp_quic'],registry_expires_at=now()+interval '5 minutes' WHERE id=$1`, n.id)
	start := func(epoch string, expected int64) (int, relayNodeLeaseDocument) {
		raw, _ := json.Marshal(relayNodeStart{NodeID: n.id, ExpectedGeneration: expected, ProcessEpoch: epoch})
		req := httptest.NewRequest(http.MethodPost, "/v1/relay/nodes/start", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		n.service.handleRelayStart(rec, req)
		var lease relayNodeLeaseDocument
		_ = json.Unmarshal(rec.Body.Bytes(), &lease)
		return rec.Code, lease
	}
	if code, _ := start(n.epoch+"-stale", n.generation+5); code != http.StatusConflict {
		t.Fatalf("stale generation with a live holder: status %d, want 409", code)
	}
	n.exec(ctx, `UPDATE control_tunnel_nodes SET registry_expires_at=now()-interval '1 minute' WHERE id=$1`, n.id)
	if code, lease := start(n.epoch+"-adopt", n.generation+5); code != http.StatusOK || lease.Generation != n.generation+6 {
		t.Fatalf("adoption: status %d generation %d, want 200 and %d", code, lease.Generation, n.generation+6)
	}
}
