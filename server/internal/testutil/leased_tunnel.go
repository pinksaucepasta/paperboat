package testutil

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// LeasedTunnel is a temporary tunnel as the server writes one: the tunnel, its one route and its lease. Serve gives it
// its endpoint.
type LeasedTunnel struct {
	ID, Host, Account, Team, Machine string
	Session, SessionKind             string    // default "session", "foreground"
	Scheme, Target                   string    // default "http", "127.0.0.1:3000"
	AccessMode                       string    // default "public"
	Created, Deadline                time.Time // default now, an hour from now
	Expires                          time.Time // default never
	EndReason                        string    // set: it ended at Ended (default now)
	Ended                            time.Time
	Ready                            bool // the owner machine reported everything ready
}

// Route is the id of a temporary tunnel's one route.
func (l LeasedTunnel) Route() string { return "rte_" + l.ID + "_default" }

func (l LeasedTunnel) Insert(t testing.TB, store *sql.DB) {
	t.Helper()
	if err := l.TryInsert(t.Context(), store); err != nil {
		t.Fatalf("temporary tunnel %s: %v", l.ID, err)
	}
}

// TryInsert is Insert for a tunnel the database may refuse.
func (l LeasedTunnel) TryInsert(ctx context.Context, store *sql.DB) error {
	tx, err := store.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	timestamp := func(value time.Time) sql.NullTime { return sql.NullTime{Time: value, Valid: !value.IsZero()} }
	allocation, edge, origin, state := "pending", "pending", "unknown", "active"
	if l.Ready {
		allocation, edge, origin = "ready", "ready", "ready"
	}
	if l.EndReason != "" {
		allocation, edge, state = "released", "released", "deleted"
		if l.Ended.IsZero() {
			l.Ended = time.Now()
		}
	} else {
		l.Ended = time.Time{}
	}
	if l.Created.IsZero() {
		l.Created = time.Now()
	}
	if l.Deadline.IsZero() {
		l.Deadline = time.Now().Add(time.Hour)
	}
	label, _, _ := strings.Cut(l.Host, ".")
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO paperboat.tunnel_leases(tunnel_id,owner_machine_id,owner_session_id,owner_session_kind,lease_deadline,last_renewed_at,allocation_state,edge_state,origin_state,ready_at,end_reason)
 VALUES($1,$2,$3,$4,$5,now(),$7::text,$8,$9,CASE WHEN $10 THEN $6::timestamptz END,NULLIF($11,''))`,
			[]any{l.ID, l.Machine, cmp.Or(l.Session, "session"), cmp.Or(l.SessionKind, "foreground"), l.Deadline, l.Created, allocation, edge, origin, l.Ready, l.EndReason}},
		{`INSERT INTO paperboat.tunnels(id,account_id,owner_team_id,name,desired_state,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,expires_at,created_at,updated_at,deleted_at)
 VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7,'https://'||$8::text,$9,$2,$10,$11,$11,$12)`,
			[]any{l.ID, l.Account, l.Team, label, state, cmp.Or(l.AccessMode, "public"), EndpointID(l.ID), l.Host, l.Machine, timestamp(l.Expires), l.Created, timestamp(l.Ended)}},
		{`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,tls_verification,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at,deleted_at)
 VALUES($1,$2,'default','http','managed',$3,$4::text,$5,CASE $4::text WHEN 'https' THEN 'system' ELSE 'not_applicable' END,$6,$7,$7,$8,$8,$9)`,
			[]any{l.Route(), l.ID, l.Host, cmp.Or(l.Scheme, "http"), cmp.Or(l.Target, "127.0.0.1:3000"), state, l.Account, l.Created, timestamp(l.Ended)}},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ServedLease serves an existing temporary tunnel on its owner machine's runtime carrier to an edge: the agent's
// carrier, the tunnel's endpoint, its route at RouteRevision and an edge assignment at AssignmentGeneration that the
// edge observed ready, so preview_routes lists the tunnel ready.
type ServedLease struct {
	Suffix, Tunnel, Account, Machine, Node, Epoch, PublicKey string
	RouteRevision, WorkerGeneration, ConfigGeneration        int64
	AssignmentGeneration                                     int64
	AccessMode                                               string // default "team"
	Now                                                      time.Time
}

// Serve inserts the rows through exec. The caller deletes the machine's control environment at cleanup, which
// removes the carrier route (and with it the carrier).
func (p ServedLease) Serve(t *testing.T, exec func(string, ...any)) {
	t.Helper()
	carrierRoute, endpoint := "runtime_"+p.Suffix, "lease_"+p.Tunnel
	session := fmt.Sprintf("session_00000000-0000-4000-8000-%012d", time.Now().UnixNano()%1e12)
	admission := fmt.Sprintf(`{"binding":{"tunnel_id":"pvc-tun-%s","connector_id":"pvc-con-%s","config_generation":%d,"edge_carrier_server_spki_sha256":"sha256:%s","edge_carrier_server_certificate_chain_pem":"test-public-certificate-chain"},"config_content_hash":"sha256:%s","edge_endpoints":["h2://edge.example.test:25001","h3://edge.example.test:25002"]}`, p.Suffix, p.Suffix, cmp.Or(p.ConfigGeneration, 1), strings.Repeat("b", 64), strings.Repeat("a", 64))
	exec(`UPDATE paperboat.tunnel_leases SET ready_at=$2 WHERE tunnel_id=$1`, p.Tunnel, p.Now)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state) SELECT environment_id,environment_id,user_id,'active' FROM paperboat.user_machines WHERE id=$1 ON CONFLICT DO NOTHING`, p.Machine)
	exec(`INSERT INTO paperboat.control_routes(id,environment_id,kind,public_host,target_host,target_port) SELECT $1,environment_id,'runtime_https_wss',$1||'.runtime.example.test','127.0.0.1',38080 FROM paperboat.user_machines WHERE id=$2`, carrierRoute, p.Machine)
	exec(`INSERT INTO paperboat.runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,preview_session_id,admission,expires_at,active) VALUES($1,$2,$3,1,$4,'process_engine',1,$5,$6,$7,1,$8,$8,$9::jsonb,$10,true)`, carrierRoute, p.Machine, p.Account, cmp.Or(p.WorkerGeneration, 1), p.Node, p.Epoch, p.PublicKey, session, admission, p.Now.Add(20*time.Minute))
	exec(`INSERT INTO paperboat.endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'lease',$2,$3,$4,'lease',$5)`, endpoint, p.Account, p.Machine, cmp.Or(p.AccessMode, "team"), p.Tunnel)
	exec(`INSERT INTO paperboat.endpoint_routes(id,endpoint_id,hostname,protocol,revision) VALUES($1,$2,$3,'http',$4)`, p.Tunnel, endpoint, "pv-"+strings.ReplaceAll(p.Suffix, "_", "-")+".preview.example.test", cmp.Or(p.RouteRevision, 1))
	exec(`INSERT INTO paperboat.endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation,observed_ready,observed_at) VALUES($1,$2,$3,$4,$5,$6,true,$7)`, p.Tunnel, endpoint, p.Node, p.Epoch, session, cmp.Or(p.AssignmentGeneration, 1), p.Now)
}
