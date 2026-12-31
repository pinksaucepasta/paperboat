// Package flowlog is the network flow log (L11): rows of the native streams a machine admitted or refused, identical
// short ones sharing one, and of the refusals the server decided, kept by the workspace's plan
// (config.Business.FlowRetention*). Traffic through an exit node never names its destination or port.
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
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/resourceusage"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
)

const (
	// DeliveryWindow is how long after its last activity a flow may still be reported, as for native usage.
	DeliveryWindow = 7 * 24 * time.Hour
	// clockSkew is how far ahead of the server a host clock may be.
	clockSkew = 2 * time.Minute
	// maxOpenFlows bounds a machine's open (non-final) rows, as the host bounds its flows (allowed and refused): an
	// open row's last_seen moves with every update, so without this a host could keep rows past retention forever.
	maxOpenFlows = 2048 + 512
	// maxServerDenialsPerHour bounds one person's server refusal rows per machine and workspace, so one person's tries
	// never push out another's.
	maxServerDenialsPerHour = 120
	// maxClosedRows bounds the closed rows a late try steps past to start its own.
	maxClosedRows = 4
)

var (
	flowID      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	identifier  = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	hostReasons = map[string]bool{"header_invalid": true, "deadline_passed": true, "credential": true, "scope": true,
		"unavailable": true, "login_not_allowed": true, "revoked": true}
	serverReasons = map[string]bool{"policy": true, "machine_not_in_workspace": true, "team_sso_required": true, "port_not_allowed": true,
		"private_access_off": true, "outside_token_scope": true, "outside_recipe_reach": true}
	closeReasons = map[string]bool{"closed": true, "revoked": true, "host_restarted": true}
)

type Service struct {
	db  *db.DB
	cfg config.Business
	// Now is the clock (tests); nil is time.Now.
	Now func() time.Time
	// writes, pending and dropped are Later's.
	writes  chan struct{}
	pending sync.WaitGroup
	dropped atomic.Int64
}

func New(store *db.DB, cfg config.Business) *Service {
	return &Service{db: store, cfg: cfg, writes: make(chan struct{}, maxPendingWrites)}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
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
	if !flowID.MatchString(f.ID) || !contains(Consumers, f.Consumer) || f.UploadBytes < 0 || f.DownloadBytes < 0 || f.Count < 1 || f.Count > math.MaxInt32 {
		return false
	}
	switch f.Outcome {
	case "allowed":
		// Only a row that still takes connections in has one open beside the others it counts.
		if f.Reason != "" || (f.Count > 1 && f.EndedAt == nil && !f.Growing) {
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
	case "direct":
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
	consumer, service, target                                           string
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
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT sum(rows) FROM flow_ingest_hours WHERE machine_id=$1 AND hour=$2),0),(SELECT count(*) FROM flow_events WHERE dst_machine_id=$1 AND final_sequence IS NULL AND path_mode<>'server')`, machine, hour).Scan(&used, &open); err != nil {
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
			if r.consumer == peerconsumer.PrivateTCP || r.consumer == peerconsumer.PrivateUDP {
				if r.target, err = namedTarget(func(query string, args ...any) scanner { return tx.QueryRow(ctx, query, args...) }, machine, r.workspace, r.service, r.target); err != nil {
					return err
				}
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
			final := f.EndedAt != nil && !f.Growing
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

// resolve finds the flow's workspace, source and target from server rows. An allowed flow needs the same authority
// its usage report needs (resourceusage.RecordNative), a console channel the attachment the server admitted;
// ok=false rejects it. A denied flow is the workspace's that decides the peer when the peer can reach the machine,
// else the machine's own; it names its source only when the peer endpoint belongs to that account.
func resolve(ctx context.Context, tx *db.Tx, machine string, generation int64, ownWorkspace string, f nativeflow.Flow, now time.Time) (row, bool, error) {
	r := row{nodeID: f.NodeID, consumer: f.Consumer, target: f.Target}
	if f.Mode == "edge" {
		r.nodeID = "" // an edge node is only ever the access session's (set below), never the host's word
	}
	if f.Mode == "relay" && f.NodeID != "" {
		// As resourceusage.RecordNative: a host cannot disclose a private operator's node by naming it; a node the
		// server does not know, or the machine may not see, is stored as none.
		var visible bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM control_tunnel_nodes n LEFT JOIN selfhost_installations i ON i.node_id=n.id
 WHERE n.id=$1 AND (i.id IS NULL OR i.scope_kind='global' OR EXISTS(SELECT 1 FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=i.id AND paperboat.selfhost_scope_visible(u.scope_kind,u.scope_id,(SELECT user_id FROM user_machines WHERE id=$2 AND installation_generation=$3)))))`, f.NodeID, machine, generation).Scan(&visible); err != nil {
			return r, false, fmt.Errorf("read flow node: %w", err)
		}
		if !visible {
			r.nodeID = ""
		}
	}
	cap := resourceusage.ConsumerCapability(f.Consumer)
	if f.Consumer == nativeflow.ExitNode {
		cap = "private_access"
	}
	peerWorkspace := "" // a denied row's deciding workspace, used once the peer's endpoint proves the account
	var kind, resourceName, source, service, guest string
	// known reports whether the machine's workspaces know the peer (a member it is shared with), by the decision about it.
	known := func(reason sql.NullString) bool {
		return !reason.Valid || reason.String == "policy" || reason.String == "team_sso_required"
	}
	if f.Outcome == "allowed" {
		var allowed bool
		var actor sql.NullString
		var err error
		if f.AccessSessionID != "" && f.AccessSessionID != machine {
			var edgeNode string
			// A console channel (files, Inbox, inspector, recording) is admitted by its attachment, which grants no
			// capability: the attachment itself, on the edge, is its authority.
			browser := f.Consumer == nativeflow.Files || f.Consumer == peerconsumer.Inspector || f.Consumer == peerconsumer.Recording
			err = tx.QueryRow(ctx, `SELECT u.workspace_id,u.actor_account_id,($4<>'' AND $4=ANY(u.capabilities) OR $10 AND $7='edge' AND u.resource_kind IN ('channel','machine')) AND ($7<>'edge' OR (u.edge_node_id<>'' AND ($8='' OR u.edge_node_id=$8))),u.edge_node_id,u.resource_kind,u.resource_name,coalesce(a.machine_service_source_kind,''),coalesce(a.machine_service_source_id,''),coalesce(u.guest_label,'')
 FROM native_usage_authorities u LEFT JOIN user_machine_access_sessions a ON a.id=u.access_session_id
 WHERE u.access_session_id=$1 AND u.machine_id=$2 AND u.installation_generation=$3 AND u.retain_until>$5 AND u.admitted_at<=$6 AND u.expires_at>=$9 FOR SHARE OF u`,
				f.AccessSessionID, machine, generation, cap, now, f.StartedAt.Add(clockSkew), f.Mode, f.NodeID, f.StartedAt.Add(-clockSkew), browser).Scan(&r.workspace, &actor, &allowed, &edgeNode, &kind, &resourceName, &source, &service, &guest)
			if f.Mode == "edge" {
				r.nodeID = edgeNode
			}
			// Nobody signed in (a code guest, a shared link's viewer): the authority's account is the owner's, who it is not.
			if guest != "" {
				actor, r.srcEmail = sql.NullString{}, guest
			}
		} else if f.PeerAccountID != "" && peerconsumer.Offline(f.Consumer) && f.Mode != "edge" {
			// A stream the host admitted from its own rules: attributed like its usage, also when the peer lost access since.
			var reason sql.NullString
			err = tx.QueryRow(ctx, `SELECT d.workspace,d.reason FROM machine_access_decision($1,$2,$3,false,NULL) d`, f.PeerAccountID, machine, cap).Scan(&r.workspace, &reason)
			if allowed = true; known(reason) {
				actor.String = f.PeerAccountID
			} else {
				r.workspace = ownWorkspace
			}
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
			// Only a peer the machine's workspaces know moves the row there and is named.
			if known(reason) {
				peerWorkspace = workspace
				r.srcAccount = f.PeerAccountID
			}
		}
	}
	switch {
	case source == "exit" || r.consumer == nativeflow.ExitNode:
		r.consumer, r.target = nativeflow.ExitNode, ""
	case r.consumer == peerconsumer.PrivateTCP || r.consumer == peerconsumer.PrivateUDP:
		if source == "lan_service" {
			r.service = service
		}
	case kind == "terminal" && (r.consumer == peerconsumer.Terminal || r.consumer == peerconsumer.Exec):
		r.target = resourceName // the terminal's name, never a command line
	}
	if f.Mode == "edge" {
		r.srcMachineName = "Console"
	}
	if r.srcAccount == "" {
		return r, true, nil
	}
	var endpoint, srcMachine, srcMachineName sql.NullString
	var email sql.NullString
	// A computer's sign-in names its machine; the phone app's is no machine and says so.
	err := tx.QueryRow(ctx, `SELECT left(u.primary_email,320),p.endpoint_id,coalesce(p.machine_id,c.user_machine_id),left(coalesce(m.alias,CASE WHEN c.device_type='app' THEN 'App' END),256) FROM users u LEFT JOIN LATERAL (SELECT endpoint_id,machine_id FROM peer_network_identities WHERE user_id=u.id AND endpoint_id=$2 LIMIT 1) p ON true LEFT JOIN cli_client_sessions c ON c.id=p.endpoint_id AND c.user_id=u.id LEFT JOIN user_machines m ON m.id=coalesce(p.machine_id,c.user_machine_id) WHERE u.id=$1`, r.srcAccount, f.PeerEndpointID).Scan(&email, &endpoint, &srcMachine, &srcMachineName)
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
	r.srcEmail, r.srcMachine = email.String, srcMachine.String
	if f.Mode != "edge" {
		r.srcMachineName = srcMachineName.String
	}
	return r, true, nil
}

type scanner interface{ Scan(...any) error }

// namedTarget is what a private connection's row says it reached, from the host's port or host:port: a published app
// or device (service) by its name and port, an address in a published network as it is, and the machine's own port by
// its name where it has one, as the row's workspace names them. An address that is not of what was published says nothing: whoever asked made it up.
func namedTarget(query func(string, ...any) scanner, machine, workspace, service, target string) (string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		port = target // the machine's own port
	}
	number, err := strconv.Atoi(port)
	if err != nil || (service == "") != (port == target) {
		return target, nil
	}
	var name, kind, published string
	if service != "" {
		err = query(`SELECT coalesce(max(name),''),coalesce(max(kind),''),coalesce(max(target),'') FROM machine_port_names WHERE id=$1 AND machine_id=$2 AND coalesce('team:'||owner_team_id,'personal:'||owner_account_id)=$3`, service, machine, workspace).Scan(&name, &kind, &published)
	} else {
		err = query(`SELECT coalesce((SELECT n.name FROM machine_port_names n WHERE n.kind='port' AND n.port=$2 AND (n.machine_id=$1 OR n.machine_id IS NULL)
 AND coalesce('team:'||n.owner_team_id,'personal:'||n.owner_account_id)=$3
 ORDER BY n.machine_id IS NULL,n.scope<>'machine',n.name LIMIT 1),'')`, machine, number, workspace).Scan(&name)
	}
	if err != nil {
		return "", fmt.Errorf("read flow target: %w", err)
	}
	if service != "" {
		address, _ := netip.ParseAddr(host)
		if published == "" || !strings.EqualFold(host, published) && !lanaddr.Covers(published, address) {
			return "", nil
		}
		if kind != "host" && kind != "host_port" {
			return target, nil
		}
	}
	if name == "" {
		return target, nil
	}
	return name + ":" + port, nil
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// upsert stores or grows a flow. A row is final once it has ended and takes no more connections in (Growing);
// final rows never change. An open allowed row that comes back
// denied becomes that denied row (outcome and reason change, its attribution stays) rather than being counted
// accepted and left open.
func upsert(ctx context.Context, tx *db.Tx, key, machine, machineName string, r row, f nativeflow.Flow, final bool) error {
	session := f.AccessSessionID
	// A host-rules stream's session is the host itself; a refusal has none; an exit node's session names its port.
	if f.Outcome == "denied" || session == machine || r.consumer == nativeflow.ExitNode {
		session = ""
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
		null(session), r.consumer, null(r.target), f.Mode, null(r.nodeID), f.StartedAt, f.LastSeen, f.EndedAt, null(f.CloseReason),
		f.UploadBytes, f.DownloadBytes, f.Outcome, null(f.Reason), f.Count, final)
	if err != nil {
		return fmt.Errorf("persist flow: %w", err)
	}
	return nil
}

// serverConsumer names the consumer of a capability the server refuses: the one consumer decided under it
// (resourceusage.ConsumerCapability), else "unknown".
func serverConsumer(capability string) string {
	consumer := "unknown"
	for _, c := range Consumers {
		if resourceusage.ConsumerCapability(c) == capability {
			if consumer != "unknown" {
				return "unknown"
			}
			consumer = c
		}
	}
	return consumer
}

// Refusal is an access the server refused.
type Refusal struct {
	Machine, Actor string
	// Capability names what was asked for; Consumer, when set, says it more exactly (private_tcp, exit_node).
	Capability, Consumer, Reason string
	// Workspace decided the refusal (machine_access_decision); "" decides it here.
	Workspace string
	// Service and Target are a private connection's published service and its port or host:port.
	Service, Target string
	// CLISession is the sign-in that asked; Console says it was the console in a browser.
	CLISession string
	Console    bool
}

// refusalWorkspace is the workspace of a refusal: machine $1, actor $2, reason $3 and the workspace that decided it $4 ("":
// the one service $5 is of, else the only one of the actor's that can).
const refusalWorkspace = `SELECT CASE WHEN $3<>'machine_not_in_workspace' AND (d.decided=o.own OR EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=m.id AND b.active AND 'team:'||b.team_id=d.decided)) THEN d.decided ELSE o.own END
FROM paperboat.user_machines m CROSS JOIN LATERAL (SELECT coalesce('team:'||m.owner_team_id,'personal:'||m.user_id) own) o
CROSS JOIN LATERAL (SELECT coalesce(nullif($4::text,''),(SELECT coalesce('team:'||n.owner_team_id,'personal:'||n.owner_account_id) FROM paperboat.machine_port_names n WHERE n.id=$5 AND n.machine_id=m.id),
	CASE WHEN (SELECT count(*) FROM paperboat.team_resource_bindings b JOIN paperboat.team_members t ON t.team_id=b.team_id AND t.account_id=$2 AND t.active WHERE b.resource_kind='machine' AND b.resource_id=m.id AND b.active)>1 THEN o.own
	ELSE (SELECT workspace FROM paperboat.machine_access_decision($2,m.id,'private_access',false,NULL)) END) decided) d
WHERE m.id=$1 AND m.deleted_at IS NULL`

// RecordDenied writes the flow row of a refusal the server decided: one row an hour for one person asking the same
// thing from the same place for the same reason, which counts the tries and is final once the hour is over (Prune), so
// an audit stream gets the whole count. It is in the workspace that decided it; where several of the actor's teams hold
// the machine and none was named, and for an actor the machine's workspaces do not know, in the machine's own. Other
// reasons are not flows.
func (s *Service) RecordDenied(ctx context.Context, in Refusal) error {
	if !serverReasons[in.Reason] {
		return nil
	}
	var ws string
	err := s.db.SQL().QueryRowContext(ctx, refusalWorkspace, in.Machine, in.Actor, in.Reason, in.Workspace, in.Service).Scan(&ws)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the machine is gone
	}
	if err != nil {
		return fmt.Errorf("read refusal workspace: %w", err)
	}
	consumer, target := in.Consumer, ""
	if consumer == "" {
		consumer = serverConsumer(in.Capability)
	}
	if consumer != nativeflow.ExitNode && in.Target != "" {
		if target, err = namedTarget(func(query string, args ...any) scanner { return s.db.SQL().QueryRowContext(ctx, query, args...) }, in.Machine, ws, in.Service, in.Target); err != nil {
			return err
		}
	}
	console := sql.NullString{String: "Console", Valid: in.Console}
	// One clock for the row's hour, its start and the hourly cap, and Prune closes by the same.
	now := s.now()
	digest := sha256.Sum256([]byte(strings.Join([]string{in.Machine, in.Actor, consumer, in.Reason, ws, target, in.CLISession, console.String,
		now.Truncate(time.Hour).Format(time.RFC3339)}, "\x00")))
	// Past the hourly cap a new refusal is not logged but counted, like the host's rows over its caps.
	const insert = `WITH c AS (SELECT w.ws,m.id,m.alias,EXISTS(SELECT 1 FROM flow_events WHERE flow_key=$1)
 OR (SELECT count(*) FROM flow_events e WHERE e.workspace_id=w.ws AND e.dst_machine_id=m.id AND e.src_account_id=$3 AND e.path_mode='server' AND e.started_at>$14::timestamptz-interval '1 hour')<$10 room
FROM user_machines m CROSS JOIN (SELECT $6::text ws) w
WHERE m.id=$2 AND m.deleted_at IS NULL AND CASE audit_retention_class(w.ws) WHEN 'team' THEN $7::float8 WHEN 'pro' THEN $8::float8 ELSE $9::float8 END>0),
src AS (SELECT m.id,left(coalesce(m.alias,CASE WHEN s.device_type='app' THEN 'App' END),256) name FROM cli_client_sessions s LEFT JOIN user_machines m ON m.id=s.user_machine_id WHERE s.id=$11 AND s.user_id=$3),
ins AS (INSERT INTO flow_events AS f(flow_key,workspace_id,dst_machine_id,dst_machine_name,src_account_id,src_email,src_machine_id,src_machine_name,consumer,target,path_mode,started_at,last_seen,ended_at,outcome,reason)
SELECT $1,c.ws,c.id,left(c.alias,256),$3,(SELECT left(primary_email,320) FROM users WHERE id=$3),(SELECT id FROM src),coalesce((SELECT name FROM src),$12),$4,nullif($13,''),'server',$14::timestamptz,$14::timestamptz,$14::timestamptz,'denied',$5
FROM c WHERE c.room ON CONFLICT(flow_key) DO UPDATE SET count=f.count+1,last_seen=EXCLUDED.last_seen,ended_at=EXCLUDED.ended_at WHERE f.final_sequence IS NULL RETURNING 1),
past AS (INSERT INTO flow_ingest_hours(machine_id,workspace_id,hour,dropped) SELECT c.id,c.ws,date_trunc('hour',$14::timestamptz,'UTC'),1 FROM c WHERE NOT c.room
ON CONFLICT(machine_id,hour,workspace_id) DO UPDATE SET dropped=flow_ingest_hours.dropped+1)
SELECT EXISTS(SELECT 1 FROM c WHERE c.room) AND NOT EXISTS(SELECT 1 FROM ins)`
	// A row already closed has gone to the audit streams as it is: the try starts the next row under the key.
	key := "s:" + hex.EncodeToString(digest[:])
	for range maxClosedRows {
		var closed bool
		err := s.db.SQL().QueryRowContext(ctx, insert, key, in.Machine, in.Actor, consumer, in.Reason, ws,
			s.cfg.FlowRetentionTeam.Seconds(), s.cfg.FlowRetentionPro.Seconds(), s.cfg.FlowRetentionFree.Seconds(), maxServerDenialsPerHour, in.CLISession, console, target, now).Scan(&closed)
		if err != nil {
			return fmt.Errorf("persist server flow refusal: %w", err)
		}
		if !closed {
			return nil
		}
		key += "+"
	}
	return errors.New("persist server flow refusal: every row of this hour is closed")
}
