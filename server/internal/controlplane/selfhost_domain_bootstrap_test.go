package controlplane

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/google/uuid"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// checkFailedRenewalsKeepTheDomain: one failed renewal, then a second, took a domain off the edges weeks before its
// certificate ended. It is served while the certificate is valid and stays due for renewal; a domain that never had a
// certificate, or whose certificate ended or was revoked, is not served.
func checkFailedRenewalsKeepTheDomain(t *testing.T, database *db.DB, domain string, served func() bool) {
	t.Helper()
	ctx := context.Background()
	at := func(d time.Duration) sql.NullTime { return sql.NullTime{Time: time.Now().UTC().Add(d), Valid: true} }
	due := func(in time.Duration) bool {
		t.Helper()
		rows, err := database.Queries().ListDueTunnelCertificateDomainsV1(ctx, dbsqlc.ListDueTunnelCertificateDomainsV1Params{Now: at(in).Time, RowLimit: 10000})
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(rows, func(d dbsqlc.TunnelDomain) bool { return d.ID == domain })
	}
	for _, state := range []string{"renewing", "failed", "failed"} {
		var generation int64
		if err := database.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.tunnel_domains WHERE id=$1`, domain).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		row, err := database.Queries().MarkTunnelDomainCertificateFailureV1(ctx, dbsqlc.MarkTunnelDomainCertificateFailureV1Params{DomainID: domain, ExpectedGeneration: generation, Now: at(0), RetryAt: at(time.Hour), FailureCode: sql.NullString{String: "acme_failed", Valid: true}})
		if err != nil || row.CertificateState != state || row.CertificateFailureCode.String != "acme_failed" {
			t.Fatalf("a failed renewal = %+v, %v, want state %s with its reason", row, err, state)
		}
		if !served() {
			t.Errorf("a failed renewal (%s) took the domain off the edge although its certificate is valid", state)
		}
		if due(0) || !due(2*time.Hour) {
			t.Errorf("%s: due now=%v, after its retry time=%v, want only the second", state, due(0), due(2*time.Hour))
		}
	}
	for what, change := range map[string]string{"the certificate ended": `certificate_expires_at=now()-interval '1 minute'`, "never issued": `certificate_reference=NULL`, "revoked": `certificate_state='revoked'`} {
		set := func(assignments string) {
			t.Helper()
			if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_domains SET `+assignments+` WHERE id=$1`, domain); err != nil {
				t.Fatal(err)
			}
		}
		set(change)
		if served() {
			t.Errorf("%s: the edge still serves the domain", what)
		}
		set(`certificate_state='ready',certificate_reference='cert_ref',certificate_expires_at=now()+interval '20 days',certificate_retry_at=NULL`)
	}
}

func TestScopedTunnelDomainBootstrapOnPostgres(t *testing.T) {
	database, f := newFaultPostgresFixture(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.insertEngine(t, database)
	service := &EdgeService{store: database, clock: func() time.Time { return f.now }}
	read := func() []dbsqlc.ListTunnelEdgeRouteAssignmentsForNodeV1Row {
		t.Helper()
		rows, err := service.ListTunnelEdgeRouteAssignmentsForNodeV1(ctx, f.nodeID, f.epoch)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if rows := read(); len(rows) != 1 || rows[0].ScopedDomainHostname != "" {
		t.Fatalf("managed projection = %+v", rows)
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=$2 WHERE id=$1`, f.nodeID, f.configHash)
	installation := "installation_" + f.suffix
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$2,$3,$3,'ciphertext','domain bootstrap','tunnel','account',$4,$1,true)`, installation, f.nodeID, f.configHash, f.accountID)
	t.Cleanup(func() {
		_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_pool_policies WHERE scope_kind='account' AND scope_id=$1`, f.accountID)
		_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, installation)
	})
	// An account's self-hosted-only pool with a public-ingress edge: the edge is eligible only for a route whose
	// workspace domain is verified, and a node belonging to another workspace is refused even with verified DNS.
	exec(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv4='93.184.216.35',public_ingress_verified_at=now(),last_heartbeat_at=now() WHERE id=$1`, f.nodeID)
	exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY[$2])`, f.accountID, installation)
	f.setCarrierHost(t, database, false)
	if rows := read(); len(rows) != 0 {
		t.Fatalf("scoped route without owned domain was admitted: %+v", rows)
	}
	otherAccount, otherNode, otherInst := "other_acct_"+f.suffix, "other_node_"+f.suffix, "other_inst_"+f.suffix
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, otherAccount)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host,tls_spki_sha256,public_ingress_ipv4,public_ingress_verified_at)
 VALUES($1,'default','1.0','other_epoch','ready',true,now(),'other','other',ARRAY['edge'],ARRAY['http2','http3'],0,now(),now()+interval '1 hour',$1||'.example.test',$2,'93.184.216.36',now())`, otherNode, f.configHash)
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$2,decode(md5($1)||md5($1),'hex'),decode(md5($2)||md5($2),'hex'),'ciphertext','other node','tunnel','account',$3,$1,true)`, otherInst, otherNode, otherAccount)
	exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY[$2])`, otherAccount, otherInst)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.selfhost_pool_policies WHERE scope_kind='account' AND scope_id=$1`, otherAccount)
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, otherInst)
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, otherNode)
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, otherAccount)
	})
	routeEligible := func(node string) (ok bool) {
		t.Helper()
		if err := database.SQL().QueryRowContext(ctx, `SELECT paperboat.node_route_eligible($1,$2,$3)`, node, f.accountID, f.routeID).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	domain := "domain_" + f.suffix
	hostname := "custom-" + f.suffix + ".example.test"
	ws := strings.ReplaceAll(uuid.NewString(), "-", "")
	exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','pending',$2)`, "wsd_"+ws, f.accountID, ws+".example.test")
	exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id)
 VALUES($1,$2,$3,$4,$5,'exact','dns:test','own.example.test','managed','pending','unknown','clear',$6)`, domain, f.accountID, f.tunnelID, f.routeID, hostname, "wsd_"+ws)
	if rows := read(); len(rows) != 0 || routeEligible(f.nodeID) {
		t.Fatalf("unverified custom domain admitted: rows=%+v eligible=%v", rows, routeEligible(f.nodeID))
	}
	exec(`UPDATE paperboat.workspace_domains SET ownership_state='verified' WHERE id=$1`, "wsd_"+ws)
	if !routeEligible(f.nodeID) {
		t.Fatal("verified custom domain was refused on its own workspace's node")
	}
	if routeEligible(otherNode) {
		t.Fatal("node of another workspace was admitted by node_route_eligible")
	}
	rows := read()
	if len(rows) != 1 || rows[0].ScopedDomainHostname != hostname || rows[0].ScopedDomainMatchType != "exact" || rows[0].DomainBindings != "[]" {
		t.Fatalf("pre-TLS bootstrap = %+v", rows)
	}
	// Every path at the hostname is served by the workspace's own server, not only the route the hostname is bound to.
	for name, eligible := range map[string]bool{hostname: true, "other-" + hostname: false} {
		path := "rte_path_" + f.suffix
		exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'path','http','exact',$3,'/api','http','127.0.0.1:3001',$4,$4)`, path, f.tunnelID, name, f.accountID)
		var got bool
		if err := database.SQL().QueryRowContext(ctx, `SELECT paperboat.node_route_eligible($1,$2,$3)`, f.nodeID, f.accountID, path).Scan(&got); err != nil || got != eligible {
			t.Errorf("a path at %s on the workspace's own server = %v, %v, want %v", name, got, err, eligible)
		}
		exec(`DELETE FROM paperboat.tunnel_routes WHERE id=$1`, path)
	}
	view := tunnelEdgeRouteJSON(rows[0])
	if view["match_hostname"] != hostname || view["match_type"] != "exact" || view["public_host"] != hostname || view["wildcard_suffix"] != nil {
		t.Fatalf("custom bootstrap projection = %#v", view)
	}
	exec(`UPDATE paperboat.tunnel_domains SET certificate_state='ready',certificate_reference='cert_ref',certificate_expires_at=now()+interval '20 days' WHERE id=$1`, domain)
	rows = read()
	var aliases []map[string]any
	if err := json.Unmarshal([]byte(rows[0].DomainBindings), &aliases); err != nil || len(aliases) != 1 || aliases[0]["hostname"] != hostname {
		t.Fatalf("ready alias = %s, %v", rows[0].DomainBindings, err)
	}
	checkFailedRenewalsKeepTheDomain(t, database, domain, func() bool { return strings.Contains(read()[0].DomainBindings, hostname) })
	// A global (Paperboat-hosted) edge serves only managed-only workspaces, so the
	// pool switches to managed-only for this check and back afterwards.
	exec(`UPDATE paperboat.selfhost_installations SET scope_kind='global' WHERE id=$1`, installation)
	// A global node serves in its operator region (the claim creates it).
	region := "boot_" + f.suffix
	exec(`INSERT INTO paperboat.operator_regions(id,display_name) VALUES($1,$1)`, region)
	t.Cleanup(func() {
		database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
	})
	exec(`UPDATE paperboat.control_tunnel_nodes SET region=$2 WHERE id=$1`, f.nodeID, region)
	exec(`UPDATE paperboat.selfhost_pool_policies SET mode='managed-only',installation_ids='{}' WHERE scope_kind='account' AND scope_id=$1`, f.accountID)
	f.setCarrierHost(t, database, false)
	if rows := read(); len(rows) != 1 || rows[0].ScopedDomainHostname != "" {
		t.Fatalf("global edge lost managed hostname: %+v", rows)
	}
	exec(`UPDATE paperboat.selfhost_pool_policies SET mode='self-hosted-only',installation_ids=ARRAY[$2] WHERE scope_kind='account' AND scope_id=$1`, f.accountID, installation)
	f.setCarrierHost(t, database, false)
	exec(`UPDATE paperboat.selfhost_installations SET scope_kind='account' WHERE id=$1`, installation)
	exec(`UPDATE paperboat.tunnel_domains SET hostname=$2,match_type='one_label_wildcard',certificate_state='pending' WHERE id=$1`, domain, "*.apps-"+f.suffix+".example.test")
	view = tunnelEdgeRouteJSON(read()[0])
	if view["match_type"] != "one_label_wildcard" || view["match_hostname"] != nil || view["wildcard_suffix"] != "apps-"+f.suffix+".example.test" {
		t.Fatalf("wildcard bootstrap = %#v", view)
	}
	// A TLS route is never rewritten to the customer's name (the edge requires its managed name for passthrough):
	// the verified domain reaches the edge only as a domain binding.
	exec(`UPDATE paperboat.tunnel_routes SET protocol='tls',origin_scheme='tcp',public_tcp_listener_id='listener_tls_443',public_tcp_port=443,tls_verification='not_applicable',preserve_host=false,match_type='managed',match_hostname=(SELECT substring(stable_endpoint from 9) FROM paperboat.tunnels WHERE id=tunnel_id),wildcard_suffix=NULL,path_prefix=NULL,host_override=NULL WHERE id=$1`, f.routeID)
	exec(`UPDATE paperboat.tunnel_domains SET hostname=$2,match_type='exact',certificate_strategy='none',certificate_state='not_applicable' WHERE id=$1`, domain, hostname)
	rows = read()
	if len(rows) != 1 || rows[0].ScopedDomainHostname != "" || rows[0].MatchType != "managed" {
		t.Fatalf("TLS route was rewritten to the customer name: %+v", rows)
	}
	if err := json.Unmarshal([]byte(rows[0].DomainBindings), &aliases); err != nil || len(aliases) != 1 || aliases[0]["hostname"] != hostname {
		t.Fatalf("TLS domain binding = %s, %v", rows[0].DomainBindings, err)
	}
	exec(`UPDATE paperboat.workspace_domains SET ownership_state='failed' WHERE id=(SELECT workspace_domain_id FROM paperboat.tunnel_domains WHERE id=$1)`, domain)
	if rows := read(); len(rows) != 0 {
		t.Fatalf("revoked custom domain retained admission: %+v", rows)
	}
}

func TestScopedDomainProjectionPreservesRouteAuthority(t *testing.T) {
	row := dbsqlc.ListTunnelEdgeRouteAssignmentsForNodeV1Row{RouteID: "route_1", AssignmentID: "assignment_1", AssignmentGeneration: 3, MatchType: "managed", MatchHostname: sql.NullString{String: "managed.example.test", Valid: true}, ScopedDomainHostname: "app.customer.test", ScopedDomainMatchType: "exact", AccessMode: "private", ViewerPolicyGeneration: 7}
	view := tunnelEdgeRouteJSON(row)
	if view["route_id"] != row.RouteID || view["assignment_id"] != row.AssignmentID || view["assignment_generation"] != row.AssignmentGeneration || view["access_mode"] != row.AccessMode || view["viewer_policy_generation"] != row.ViewerPolicyGeneration || view["match_hostname"] != row.ScopedDomainHostname {
		t.Fatalf("projection = %#v", view)
	}
}
