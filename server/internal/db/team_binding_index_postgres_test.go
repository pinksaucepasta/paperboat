package db

import "testing"

// Sharing lookups name the resource and not the team; without this index each one read every binding.
func TestTeamResourceBindingsIndexedByActiveResourceOnPostgres(t *testing.T) {
	f := newCeilingTeam(t)
	if f.value(`SELECT count(*) FROM pg_index WHERE indrelid='paperboat.team_resource_bindings'::regclass AND indisvalid
		AND pg_get_indexdef(indexrelid) LIKE '%(resource_kind, resource_id) INCLUDE (team_id, generation) WHERE active'`) != 1 {
		t.Fatal("team_resource_bindings has no valid index on active (resource_kind, resource_id)")
	}
}

// A workspace's open-terminal count (billing overview, terminal admission) names the workspace; without this index each one read every admission.
func TestNativeUsageAuthoritiesIndexedByWorkspaceOnPostgres(t *testing.T) {
	f := newCeilingTeam(t)
	if f.value(`SELECT count(*) FROM pg_index WHERE indrelid='paperboat.native_usage_authorities'::regclass AND indisvalid
		AND pg_get_indexdef(indexrelid) LIKE '%(workspace_id, resource_kind, resource_id)'`) != 1 {
		t.Fatal("native_usage_authorities has no valid index on (workspace_id, resource_kind, resource_id)")
	}
}

// The per-second team entitlement expiry reads the next due paid team workspace from this index instead of every billing workspace.
func TestBillingWorkspacesTeamExpiryIndexOnPostgres(t *testing.T) {
	f := newCeilingTeam(t)
	if f.value(`SELECT count(*) FROM pg_index WHERE indrelid='paperboat.billing_workspaces'::regclass AND indisvalid
		AND pg_get_indexdef(indexrelid) LIKE '%(period_end, id) WHERE ((team_id IS NOT NULL) AND (state = ANY (ARRAY[''active''::text, ''trialing''::text])))'`) != 1 {
		t.Fatal("billing_workspaces has no valid partial index on paid team (period_end, id)")
	}
}

// The offline-audit dedup check names one machine's resource_id and a set of keys; this index answers it without reading the machine's rows.
func TestAuditEventsResourceDedupIndexOnPostgres(t *testing.T) {
	f := newCeilingTeam(t)
	if f.value(`SELECT count(*) FROM pg_index WHERE indrelid='paperboat.audit_events'::regclass AND indisvalid
		AND pg_get_indexdef(indexrelid) LIKE '%(resource_id, resource_type, idempotency_key, event_type)'`) != 1 {
		t.Fatal("audit_events has no valid index on (resource_id, resource_type, idempotency_key, event_type)")
	}
}

// Every edge usage report calls record_edge_bandwidth; as a SQL function each call planned its body again. It stays PL/pgSQL with a cached generic plan, and a report nobody owns records nothing.
func TestRecordEdgeBandwidthKeepsItsPlanOnPostgres(t *testing.T) {
	f := newCeilingTeam(t)
	if f.value(`SELECT count(*) FROM pg_proc p JOIN pg_language l ON l.oid=p.prolang WHERE p.pronamespace='paperboat'::regnamespace AND p.proname='record_edge_bandwidth'
		AND l.lanname='plpgsql' AND p.proconfig @> ARRAY['plan_cache_mode=force_generic_plan']`) != 1 {
		t.Fatal("record_edge_bandwidth is not PL/pgSQL with plan_cache_mode=force_generic_plan")
	}
	f.exec(`SELECT paperboat.record_edge_bandwidth($1,NULL,NULL,'n','no-such-route',1,'ingress',5,now(),now(),NULL)`, "no-owner")
	if f.value(`SELECT count(*) FROM paperboat.bandwidth_events WHERE operation=paperboat.bandwidth_key('edge:no-owner')`) != 0 {
		t.Fatal("a report without an owner recorded a bandwidth event")
	}
}

// An edge's pull renews every admission it holds, all the time: with a B-tree on its expiry each renewal wrote every index again (758).
func TestAdmissionRenewalsUpdateInPlaceOnPostgres(t *testing.T) {
	f := newCeilingTeam(t)
	if n := f.value(`SELECT count(*) FROM pg_index x JOIN pg_class i ON i.oid=x.indexrelid JOIN pg_am a ON a.oid=i.relam
		WHERE x.indrelid='paperboat.usage_accounting_authorities'::regclass AND a.amname<>'brin' AND pg_get_indexdef(i.oid) ~ 'retain_until|admission_expires_at'`); n != 0 {
		t.Fatalf("%d indexes keep a renewal from updating its row in place", n)
	}
}
