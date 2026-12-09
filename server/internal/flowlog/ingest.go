// Package flowlog is the network flow log (L11): one row per native stream a machine admitted or refused, and one
// per policy refusal the server decided, kept by the workspace's plan (config.Business.FlowRetention*).
package flowlog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
)

const (
	// DeliveryWindow is how long after its last activity a flow may still be reported, as for native usage.
	DeliveryWindow = 7 * 24 * time.Hour
	// clockSkew is how far ahead of the server a host clock may be.
	clockSkew = 2 * time.Minute
	// maxOpenFlows bounds a machine's open (non-final) rows, as the host bounds its open flows: an open row's
	// last_seen moves with every update, so without this a host could keep rows past retention forever.
	maxOpenFlows = 2048
	// maxServerDenialsPerHour bounds the server's own refusal rows per machine and workspace: any account that knows a
	// machine id can be refused once per capability and minute.
	maxServerDenialsPerHour = 120
)

var (
	flowID     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	identifier = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	consumers  = map[string]bool{peerconsumer.Terminal: true, peerconsumer.Exec: true, peerconsumer.SSH: true,
		peerconsumer.FileTransfer: true, peerconsumer.PrivateTCP: true, peerconsumer.PrivateHTTP: true,
		peerconsumer.Inspector: true, peerconsumer.Recording: true, peerconsumer.ConfigCompare: true, "unknown": true}
	hostReasons = map[string]bool{"header_invalid": true, "deadline_passed": true, "credential": true, "scope": true,
		"unavailable": true, "login_not_allowed": true, "revoked": true}
	closeReasons = map[string]bool{"closed": true, "revoked": true, "host_restarted": true}
)

type Service struct {
	db  *db.DB
	cfg config.Business
	// Now is the clock (tests); nil is time.Now.
	Now func() time.Time
}

func New(store *db.DB, cfg config.Business) *Service { return &Service{db: store, cfg: cfg} }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// capability is the access-policy capability a consumer is decided under (resourceusage.consumerCapability).
func capability(consumer string) string {
	if consumer == peerconsumer.FileTransfer {
		return "files"
	}
	return peerconsumer.NetworkCapability(consumer)
}

func printable(s string) bool {
	for _, r := range s {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// validFlow checks every field a host sends; a flow that fails is rejected by index, never stored.
func validFlow(f nativeflow.Flow, now time.Time) bool {
	if !flowID.MatchString(f.ID) || !consumers[f.Consumer] || f.UploadBytes < 0 || f.DownloadBytes < 0 || f.Count < 1 || f.Count > math.MaxInt32 {
		return false
	}
	switch f.Outcome {
	case "allowed":
		// A coalesced allowed row stands for streams that opened and closed in one minute.
		if f.Reason != "" || (f.Count > 1 && f.EndedAt == nil) {
			return false
		}
	case "denied":
		// A refusal is over when it is reported: it arrives final, so it says when it ended.
		if !hostReasons[f.Reason] || f.EndedAt == nil {
			return false
		}
	default:
		return false
	}
	for _, id := range []string{f.AccessSessionID, f.PeerAccountID, f.PeerEndpointID, f.NodeID} {
		if id != "" && !identifier.MatchString(id) {
			return false
		}
	}
	if len(f.Target) > nativeflow.MaxTarget || !printable(f.Target) {
		return false
	}
	switch f.Mode {
	case "direct", "unknown":
		if f.NodeID != "" {
			return false
		}
	case "relay", "edge":
	default:
		return false
	}
	if f.StartedAt.IsZero() || f.LastSeen.Before(f.StartedAt) || f.LastSeen.After(now.Add(clockSkew)) || now.Sub(f.LastSeen) > DeliveryWindow {
		return false
	}
	if (f.EndedAt == nil) != (f.CloseReason == "") {
		return false
	}
	return f.EndedAt == nil || (!f.EndedAt.Before(f.StartedAt) && !f.EndedAt.After(f.LastSeen) && closeReasons[f.CloseReason])
}

// row is a validated flow with everything the server resolved itself.
type row struct {
	workspace, srcAccount, srcEmail, srcMachine, srcMachineName, nodeID string
}

// Ingest stores one host batch. The machine is the proof's; workspace and source come from server authority rows,
// never from the body. Invalid or unauthorized flows are returned in Rejected; flows of a plan with flow logs off and
// flows past the machine's hourly cap are accepted and not stored.
func (s *Service) Ingest(ctx context.Context, machine string, generation int64, batch nativeflow.Batch) (nativeflow.Receipt, error) {
	receipt := nativeflow.Receipt{Rejected: []int{}}
	now := s.now()
	if machine == "" || generation < 1 || len(batch.Flows) > nativeflow.MaxFlows || batch.Dropped < 0 || batch.Dropped > nativeflow.MaxDropped {
		return receipt, ErrInvalid
	}
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		receipt = nativeflow.Receipt{Rejected: []int{}}
		// The native usage lock: one machine's batches (usage and flows) never interleave.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('native-usage:'||$1,0))`, machine); err != nil {
			return fmt.Errorf("lock native flows: %w", err)
		}
		var machineName, ownWorkspace string
		err := tx.QueryRow(ctx, `SELECT alias,coalesce('team:'||owner_team_id,'personal:'||user_id) FROM user_machines WHERE id=$1 AND installation_generation=$2 AND deleted_at IS NULL`, machine, generation).Scan(&machineName, &ownWorkspace)
		if errors.Is(err, sql.ErrNoRows) {
			for i := range batch.Flows {
				receipt.Rejected = append(receipt.Rejected, i)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read flow machine: %w", err)
		}
		hour := now.Truncate(time.Hour)
		var used, open int
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT sum(rows) FROM flow_ingest_hours WHERE machine_id=$1 AND hour=$2),0),(SELECT count(*) FROM flow_events WHERE dst_machine_id=$1 AND final_sequence IS NULL)`, machine, hour).Scan(&used, &open); err != nil {
			return fmt.Errorf("read flow hour: %w", err)
		}
		// Counted in the workspace each row is (or would have been) logged in; the host's own drops name no flow, so
		// they are the machine's own workspace's.
		counts := map[string]*hourCount{ownWorkspace: {dropped: batch.Dropped}}
		count := func(ws string) *hourCount {
			if counts[ws] == nil {
				counts[ws] = &hourCount{}
			}
			return counts[ws]
		}
		inserted := 0
		kept := map[string]bool{}
		for i, f := range batch.Flows {
			if !validFlow(f, now) {
				receipt.Rejected = append(receipt.Rejected, i)
				continue
			}
			r, ok, err := resolve(ctx, tx, machine, generation, ownWorkspace, f, now)
			if err != nil {
				return err
			}
			if !ok {
				receipt.Rejected = append(receipt.Rejected, i)
				continue
			}
			key := "h:" + machine + ":" + f.ID
			var stored sql.NullString
			if err := tx.QueryRow(ctx, `SELECT workspace_id FROM flow_events WHERE flow_key=$1`, key).Scan(&stored); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("read flow: %w", err)
			}
			exists := stored.Valid
			if exists {
				r.workspace = stored.String // an update keeps the row's workspace (upsert never moves it)
			}
			keep, seen := kept[r.workspace]
			if !seen {
				if keep, err = s.kept(ctx, tx, r.workspace); err != nil {
					return err
				}
				kept[r.workspace] = keep
			}
			if !keep {
				continue
			}
			final := f.EndedAt != nil || f.Outcome == "denied" || f.Count > 1
			if !exists && (used+inserted >= s.cfg.FlowRowsPerMachineHour || (!final && open >= maxOpenFlows)) {
				count(r.workspace).dropped++
				continue
			}
			if !exists && !final {
				open++
			}
			if err := upsert(ctx, tx, key, machine, machineName, r, f, final); err != nil {
				return err
			}
			if !exists {
				inserted++
				count(r.workspace).rows++
			}
		}
		// Sorted: one lock order for a machine's counter rows.
		for _, ws := range slices.Sorted(maps.Keys(counts)) {
			c := counts[ws]
			if c.rows == 0 && c.dropped == 0 {
				continue
			}
			_, err = tx.Exec(ctx, `INSERT INTO flow_ingest_hours(machine_id,workspace_id,hour,rows,dropped) VALUES($1,$2,$3,$4,$5) ON CONFLICT(machine_id,hour,workspace_id) DO UPDATE SET rows=flow_ingest_hours.rows+EXCLUDED.rows,dropped=flow_ingest_hours.dropped+EXCLUDED.dropped`, machine, ws, hour, c.rows, c.dropped)
			if err != nil {
				return fmt.Errorf("count flow hour: %w", err)
			}
		}
		return nil
	})
	return receipt, err
}

// hourCount is one workspace's share of a batch in its machine's hourly counter.
type hourCount struct {
	rows    int
	dropped int64
}

// kept reports whether the workspace's plan keeps flow logs (its FlowRetention is not 0).
func (s *Service) kept(ctx context.Context, tx *db.Tx, workspace string) (bool, error) {
	var keep bool
	err := tx.QueryRow(ctx, `SELECT CASE audit_retention_class($1) WHEN 'team' THEN $2::float8 WHEN 'pro' THEN $3::float8 ELSE $4::float8 END>0`, workspace, s.cfg.FlowRetentionTeam.Seconds(), s.cfg.FlowRetentionPro.Seconds(), s.cfg.FlowRetentionFree.Seconds()).Scan(&keep)
	if err != nil {
		return false, fmt.Errorf("read flow plan: %w", err)
	}
	return keep, nil
}

// resolve finds the flow's workspace and source from server rows. An allowed flow needs the same authority its usage
// report needs (resourceusage.RecordNative); ok=false rejects it. A denied flow is the workspace's that decides the
// peer when the peer can reach the machine, else the machine's own; it names its source only when the peer endpoint
// belongs to that account.
func resolve(ctx context.Context, tx *db.Tx, machine string, generation int64, ownWorkspace string, f nativeflow.Flow, now time.Time) (row, bool, error) {
	r := row{nodeID: f.NodeID}
	if f.Mode == "edge" {
		r.nodeID = "" // an edge node is only ever the access session's (set below), never the host's word
	}
	if f.Mode == "relay" && f.NodeID != "" {
		// As resourceusage.RecordNative: a host cannot disclose a private operator's node by naming it; a node the
		// server does not know, or the machine may not see, is stored as none.
		var visible bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM control_tunnel_nodes n LEFT JOIN selfhost_installations i ON i.node_id=n.id
 WHERE n.id=$1 AND (i.id IS NULL OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,(SELECT user_id FROM user_machines WHERE id=$2 AND installation_generation=$3))))`, f.NodeID, machine, generation).Scan(&visible); err != nil {
			return r, false, fmt.Errorf("read flow node: %w", err)
		}
		if !visible {
			r.nodeID = ""
		}
	}
	cap := capability(f.Consumer)
	peerWorkspace := "" // a denied row's deciding workspace, used once the peer's endpoint proves the account
	if f.Outcome == "allowed" {
		var allowed bool
		var actor sql.NullString
		var err error
		if f.AccessSessionID != "" && f.AccessSessionID != machine {
			var edgeNode string
			err = tx.QueryRow(ctx, `SELECT workspace_id,actor_account_id,$4<>'' AND $4=ANY(capabilities) AND ($7<>'edge' OR (edge_node_id<>'' AND ($8='' OR edge_node_id=$8))),edge_node_id FROM native_usage_authorities WHERE access_session_id=$1 AND machine_id=$2 AND installation_generation=$3 AND retain_until>$5 AND admitted_at<=$6 AND expires_at>=$9 FOR SHARE`,
				f.AccessSessionID, machine, generation, cap, now, f.StartedAt.Add(clockSkew), f.Mode, f.NodeID, f.StartedAt.Add(-clockSkew)).Scan(&r.workspace, &actor, &allowed, &edgeNode)
			if f.Mode == "edge" {
				r.nodeID = edgeNode
			}
		} else if f.PeerAccountID != "" && peerconsumer.Offline(f.Consumer) && f.Mode != "edge" {
			// A stream the host admitted from its own rules: decided like its usage and audit event.
			err = tx.QueryRow(ctx, `SELECT d.workspace,$1::text,d.reason IS NULL FROM machine_access_decision($1,$2,$3,false,NULL) d`, f.PeerAccountID, machine, cap).Scan(&r.workspace, &actor, &allowed)
		} else {
			return r, false, nil
		}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !allowed) {
			return r, false, nil
		}
		if err != nil {
			return r, false, fmt.Errorf("read flow authority: %w", err)
		}
		r.srcAccount = actor.String
	} else {
		r.workspace = ownWorkspace
		if f.PeerAccountID != "" {
			var workspace string
			var reason sql.NullString
			if err := tx.QueryRow(ctx, `SELECT d.workspace,d.reason FROM machine_access_decision($1,$2,$3,false,NULL) d`, f.PeerAccountID, machine, cap).Scan(&workspace, &reason); err != nil {
				return r, false, fmt.Errorf("read flow decision: %w", err)
			}
			// Only a peer the machine's workspaces know (a member it is shared with) moves the row there and is named.
			if !reason.Valid || reason.String == "policy" || reason.String == "team_sso_required" {
				peerWorkspace = workspace
				r.srcAccount = f.PeerAccountID
			}
		}
	}
	if r.srcAccount == "" {
		return r, true, nil
	}
	var endpoint, srcMachine, srcMachineName sql.NullString
	var email sql.NullString
	err := tx.QueryRow(ctx, `SELECT left(u.primary_email,320),p.endpoint_id,p.machine_id,left(m.alias,256) FROM users u LEFT JOIN LATERAL (SELECT endpoint_id,machine_id FROM peer_network_identities WHERE user_id=u.id AND endpoint_id=$2 LIMIT 1) p ON true LEFT JOIN user_machines m ON m.id=p.machine_id WHERE u.id=$1`, r.srcAccount, f.PeerEndpointID).Scan(&email, &endpoint, &srcMachine, &srcMachineName)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return r, false, fmt.Errorf("read flow source: %w", err)
	}
	// A denied row names its source, and moves to the peer's workspace, only when the host's endpoint belongs to the
	// account it names: otherwise a host could fill a team's log with refusals of made-up peers.
	if f.Outcome == "denied" {
		if !endpoint.Valid {
			r.srcAccount = ""
			return r, true, nil
		}
		r.workspace = peerWorkspace
	}
	r.srcEmail, r.srcMachine, r.srcMachineName = email.String, srcMachine.String, srcMachineName.String
	return r, true, nil
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// upsert stores or grows a flow. A row is final once it has ended, or at once for denied and coalesced rows (the
// host sends those only when their minute has passed); final rows never change. An open allowed row that comes back
// denied becomes that denied row (outcome and reason change, its attribution stays) rather than being counted
// accepted and left open.
func upsert(ctx context.Context, tx *db.Tx, key, machine, machineName string, r row, f nativeflow.Flow, final bool) error {
	session := f.AccessSessionID
	if f.Outcome == "denied" || session == machine {
		session = "" // a host-rules stream's session is the host itself; a refusal has none
	}
	_, err := tx.Exec(ctx, `INSERT INTO flow_events AS f (flow_key,workspace_id,dst_machine_id,dst_machine_name,src_account_id,src_email,src_machine_id,src_machine_name,access_session_id,consumer,target,path_mode,node_id,started_at,last_seen,ended_at,close_reason,bytes_up,bytes_down,outcome,reason,count,final_sequence,finalized_at)
VALUES($1,$2,$3,left($4,256),$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,CASE WHEN $23::boolean THEN nextval('flow_events_final_sequence') END,CASE WHEN $23::boolean THEN clock_timestamp() END)
ON CONFLICT(flow_key) DO UPDATE SET
 last_seen=greatest(f.last_seen,EXCLUDED.last_seen),
 bytes_up=greatest(f.bytes_up,EXCLUDED.bytes_up),bytes_down=greatest(f.bytes_down,EXCLUDED.bytes_down),count=greatest(f.count,EXCLUDED.count),
 path_mode=CASE WHEN EXCLUDED.last_seen>=f.last_seen THEN EXCLUDED.path_mode ELSE f.path_mode END,
 node_id=CASE WHEN EXCLUDED.last_seen>=f.last_seen THEN EXCLUDED.node_id ELSE f.node_id END,
 ended_at=CASE WHEN EXCLUDED.ended_at IS NOT NULL THEN greatest(EXCLUDED.ended_at,f.started_at) END,close_reason=EXCLUDED.close_reason,
 outcome=EXCLUDED.outcome,reason=EXCLUDED.reason,
 final_sequence=CASE WHEN $23::boolean THEN nextval('flow_events_final_sequence') END,
 finalized_at=CASE WHEN $23::boolean THEN clock_timestamp() END
WHERE f.final_sequence IS NULL`,
		key, r.workspace, machine, machineName, null(r.srcAccount), null(r.srcEmail), null(r.srcMachine), null(r.srcMachineName),
		null(session), f.Consumer, null(f.Target), f.Mode, null(r.nodeID), f.StartedAt, f.LastSeen, f.EndedAt, null(f.CloseReason),
		f.UploadBytes, f.DownloadBytes, f.Outcome, null(f.Reason), f.Count, final)
	if err != nil {
		return fmt.Errorf("persist flow: %w", err)
	}
	return nil
}

// serverConsumers names the consumer of a capability the server refuses (the inverse of capability); private
// access serves both private consumers, so it is unknown.
var serverConsumers = map[string]string{"terminal": peerconsumer.Terminal, "exec": peerconsumer.Exec, "managed_ssh": peerconsumer.SSH,
	"files": peerconsumer.FileTransfer, "inspector": peerconsumer.Inspector, "recording": peerconsumer.Recording, "config_compare": peerconsumer.ConfigCompare}

// RecordServerDenied writes the flow row of a policy refusal the server decided, where machine.access_denied is
// written: final at insert, one per machine and refusal key (the audit event's one-per-minute key). decided is the
// deciding workspace (machine_access_decision); an actor the machine's workspaces do not know is logged in the
// machine's own workspace. Refusals that are not access policy (token scope, recipe reach, no machine) are not flows.
func (s *Service) RecordServerDenied(ctx context.Context, machine, actor, capability, reason, decided, key string) error {
	if reason != "policy" && reason != "machine_not_in_workspace" && reason != "team_sso_required" {
		return nil
	}
	consumer := serverConsumers[capability]
	if consumer == "" {
		consumer = "unknown"
	}
	digest := sha256.Sum256([]byte(machine + "\x00" + key))
	// Past the hourly cap the refusal is not logged but counted, like the host's rows over its caps.
	_, err := s.db.SQL().ExecContext(ctx, `WITH c AS (SELECT w.ws,m.id,m.alias,(SELECT count(*) FROM flow_events e WHERE e.workspace_id=w.ws AND e.dst_machine_id=m.id AND e.path_mode='server' AND e.started_at>now()-interval '1 hour')<$10 room
FROM user_machines m CROSS JOIN LATERAL (SELECT coalesce('team:'||m.owner_team_id,'personal:'||m.user_id) own) o
CROSS JOIN LATERAL (SELECT CASE WHEN $5<>'machine_not_in_workspace' AND ($6=o.own OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=m.id AND b.active AND 'team:'||b.team_id=$6)) THEN $6 ELSE o.own END ws) w
WHERE m.id=$2 AND m.deleted_at IS NULL AND CASE audit_retention_class(w.ws) WHEN 'team' THEN $7::float8 WHEN 'pro' THEN $8::float8 ELSE $9::float8 END>0),
ins AS (INSERT INTO flow_events(flow_key,workspace_id,dst_machine_id,dst_machine_name,src_account_id,src_email,consumer,path_mode,started_at,last_seen,ended_at,outcome,reason,final_sequence,finalized_at)
SELECT $1,c.ws,c.id,left(c.alias,256),$3,(SELECT left(primary_email,320) FROM users WHERE id=$3),$4,'server',now(),now(),now(),'denied',$5,nextval('flow_events_final_sequence'),now()
FROM c WHERE c.room ON CONFLICT(flow_key) DO NOTHING)
INSERT INTO flow_ingest_hours(machine_id,workspace_id,hour,dropped) SELECT c.id,c.ws,date_trunc('hour',now(),'UTC'),1 FROM c
WHERE NOT c.room AND NOT EXISTS(SELECT 1 FROM flow_events WHERE flow_key=$1)
ON CONFLICT(machine_id,hour,workspace_id) DO UPDATE SET dropped=flow_ingest_hours.dropped+1`, "s:"+hex.EncodeToString(digest[:]), machine, actor, consumer, reason, decided,
		s.cfg.FlowRetentionTeam.Seconds(), s.cfg.FlowRetentionPro.Seconds(), s.cfg.FlowRetentionFree.Seconds(), maxServerDenialsPerHour)
	if err != nil {
		return fmt.Errorf("persist server flow refusal: %w", err)
	}
	return nil
}
