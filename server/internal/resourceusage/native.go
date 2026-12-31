package resourceusage

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/shared/nativeusage"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogcapture"
)

// usageFeatures are the consumers whose first use the product analytics counts (feature_used), by the name the
// admin adoption view shows. A nil Analytics client ignores them.
var usageFeatures = map[string]string{peerconsumer.Terminal: "terminal", peerconsumer.Exec: "exec", peerconsumer.FileTransfer: "transfer", peerconsumer.SSH: "ssh"}

var ErrDenied = errors.New("usage reporting authority unavailable")

const MaxReports = 64
const DeliveryWindow = 7 * 24 * time.Hour
const MaxCounter int64 = 1 << 40 // 1 TiB per stream/path/minute; bounds corrupt reports.
type NativeReport = nativeusage.Report

type NativeBatch = nativeusage.Batch

func validateNativeReport(r NativeReport, now time.Time) error {
	if r.AccessSessionID == "" || len(r.AccessSessionID) > 256 || r.StreamID == "" || len(r.StreamID) > 128 || len(r.NodeID) > 256 || strings.TrimSpace(r.StreamID) != r.StreamID || r.UploadBytes < 0 || r.DownloadBytes < 0 || r.UploadBytes > MaxCounter || r.DownloadBytes > MaxCounter {
		return ErrInvalid
	}
	if r.IntervalStart.IsZero() || !r.IntervalStart.Equal(r.IntervalStart.UTC().Truncate(time.Minute)) || r.IntervalEnd.Before(r.IntervalStart) || r.IntervalEnd.After(r.IntervalStart.Add(time.Minute)) || r.IntervalEnd.After(now.Add(time.Minute)) || now.Sub(r.IntervalEnd) > DeliveryWindow {
		return ErrInvalid
	}
	switch r.Mode {
	case "direct":
		if r.NodeID != "" {
			return ErrInvalid
		}
	case "relay":
	case "edge":
	default:
		return ErrInvalid
	}
	// Every stream with network access is metered by its host (shared/peerconsumer).
	if peerconsumer.NetworkCapability(r.Consumer) == "" {
		return ErrInvalid
	}
	// Host rules admit only the offline consumers (peerconsumer.Offline), never through an edge.
	if r.PeerAccountID != "" && (len(r.PeerAccountID) > 256 || r.Mode == "edge" || !peerconsumer.Offline(r.Consumer)) {
		return ErrInvalid
	}
	return nil
}

// ConsumerCapability is the access-policy capability a consumer's usage is attributed under: its network scope
// capability, except that file transfers are the policy's "files".
func ConsumerCapability(consumer string) string {
	if consumer == peerconsumer.FileTransfer {
		return "files"
	}
	return peerconsumer.NetworkCapability(consumer)
}

type NativeReceipt struct {
	Accepted        int   `json:"accepted"`
	RejectedIndices []int `json:"rejected_indices"`
}

func (s *Service) RecordNative(ctx context.Context, machine string, generation int64, batch NativeBatch) (NativeReceipt, error) {
	receipt := NativeReceipt{RejectedIndices: []int{}}
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	if machine == "" || generation < 1 || len(batch.Reports) > MaxReports || batch.UnrecordedBytes < 0 || batch.ExpiredBytes < 0 {
		return receipt, ErrInvalid
	}
	for _, r := range batch.Reports {
		if err := validateNativeReport(r, now); err != nil {
			return receipt, err
		}
	}
	// READ COMMITTED, like control usage reports: the workspace's period row is debited under its row lock, so
	// concurrent machines queue instead of aborting each other with 40001. This machine's batches are serialized by
	// an advisory lock, so what record_native_bandwidth compares a report with cannot be raced by a replay of the same report.
	err := s.Store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		receipt = NativeReceipt{RejectedIndices: []int{}}
		authorities, err := nativeAuthorities(ctx, tx, machine, generation, batch.Reports, now)
		if err != nil {
			return err
		}
		records, recorded := &pgx.Batch{}, []int{}
		nodes := map[[3]string][2]string{}
		for index := range batch.Reports {
			r, a := batch.Reports[index], &authorities[index]
			if !a.allowed {
				receipt.RejectedIndices = append(receipt.RejectedIndices, index)
				continue
			}
			if a.kind == "machine" {
				a.kind = r.Consumer
				a.name = a.machineName + " · " + strings.ReplaceAll(a.kind, "_", " ")
			}
			if r.Mode == "edge" {
				r.NodeID = a.node
			}
			hosting, nodeName := "none", ""
			if r.Mode == "relay" && r.NodeID == "" {
				hosting = "unknown"
			}
			if (r.Mode == "relay" || r.Mode == "edge") && r.NodeID != "" {
				at := [3]string{r.Mode, r.NodeID, a.workspace} // each workspace has its own name for a node
				node, known := nodes[at]
				if !known {
					if node, err = nativeNode(ctx, tx, machine, generation, a.workspace, r); err != nil {
						return err
					}
					nodes[at] = node
				}
				hosting, nodeName = node[0], node[1]
			}
			a.hosted = r.Mode == "relay" && hosting == "managed"
			// Stable per-minute cumulative records permit replay and out-of-order
			// updates without creating additional billable measurements.
			key, _ := json.Marshal([]any{machine, generation, r.AccessSessionID, r.StreamID, r.Consumer, r.Mode, r.NodeID, r.IntervalStart.UTC(), r.PeerAccountID})
			digest := sha256.Sum256(key)
			records.Queue(`SELECT record_native_bandwidth($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`, "native:"+hex.EncodeToString(digest[:]), a.workspace, a.kind, a.id, a.name, a.route,
				machine, a.machineName, r.Mode, hosting, r.NodeID, nodeName, r.UploadBytes, r.DownloadBytes, r.IntervalStart, r.IntervalEnd, a.actor)
			recorded = append(recorded, index)
		}
		refused := len(receipt.RejectedIndices)
		queueNativeReportingStatus(records, machine, generation, batch, refused, now)
		added := make([]sql.NullInt64, len(recorded))
		results := tx.SendBatch(ctx, records)
		for i := range recorded {
			if err := results.QueryRow().Scan(&added[i]); err != nil {
				return errors.Join(fmt.Errorf("persist native usage: %w", err), results.Close())
			}
		}
		if err := results.Close(); err != nil {
			return fmt.Errorf("record native usage: %w", err)
		}
		// By workspace, then oldest first: a debit keeps its workspace's billing rows locked until the commit, and one machine may
		// carry sessions of several workspaces, so in any other order two machines' batches could wait for each other.
		turns := make([]int, len(recorded))
		for i := range turns {
			turns[i] = i
		}
		slices.SortStableFunc(turns, func(a, b int) int {
			a, b = recorded[a], recorded[b]
			return cmp.Or(strings.Compare(authorities[a].workspace, authorities[b].workspace), batch.Reports[a].IntervalEnd.Compare(batch.Reports[b].IntervalEnd))
		})
		for _, i := range turns {
			index := recorded[i]
			r, a := batch.Reports[index], authorities[index]
			if !added[i].Valid {
				receipt.RejectedIndices = append(receipt.RejectedIndices, index)
				continue
			}
			// Reports are cumulative per stream and minute and may be replayed or arrive out of order, so only growth of the
			// stored record is charged, and only relay bytes carried by a hosted (managed) node: they count against the same
			// workspace pool as edge traffic (one allowance for both); direct traffic is free and customer-run relays never
			// consume Paperboat's allowance.
			if s.Debiter != nil && a.hosted && added[i].Int64 > 0 {
				// The workspace row exists for edge traffic from the first byte; a relay-only workspace gets it here.
				if _, err := tx.Exec(ctx, `INSERT INTO billing_workspaces(id,user_id,team_id) SELECT $1::text,CASE WHEN $1 LIKE 'personal:%' THEN substr($1,10) END,CASE WHEN $1 LIKE 'team:%' THEN substr($1,6) END WHERE NOT EXISTS(SELECT 1 FROM billing_workspaces WHERE id=$1) ON CONFLICT DO NOTHING`, a.workspace); err != nil {
					return fmt.Errorf("create workspace for native relay bandwidth: %w", err)
				}
				if _, _, err := s.Debiter.DebitWorkspaceBandwidthTx(ctx, tx, a.workspace, added[i].Int64, r.IntervalEnd); err != nil {
					return fmt.Errorf("debit native relay bandwidth: %w", err)
				}
			}
			receipt.Accepted++
			if feature := usageFeatures[r.Consumer]; feature != "" && a.actor.Valid {
				s.Analytics.CaptureDaily(posthogcapture.Event{Name: "feature_used", Distinct: a.actor.String, Props: map[string]string{"feature": feature}})
				s.Uses.Mark(a.actor.String, feature)
			}
		}
		slices.Sort(receipt.RejectedIndices)
		if over := len(receipt.RejectedIndices) - refused; over > 0 { // refused by record_native_bandwidth
			late := &pgx.Batch{}
			queueNativeReportingStatus(late, machine, generation, batch, over, now)
			if err := tx.SendBatch(ctx, late).Close(); err != nil {
				return fmt.Errorf("record refused native usage: %w", err)
			}
		}
		return nil
	})
	return receipt, err
}

// nativeAuthority is whom a report is attributed to; allowed is false when nothing permits it.
type nativeAuthority struct {
	workspace, kind, id, name, machineName, node, route string
	actor                                               sql.NullString
	allowed                                             bool
	hosted                                              bool // carried by one of Paperboat's own relays
}

// nativeAuthorities takes the machine's usage lock and reads the authority of every report, in one round trip.
func nativeAuthorities(ctx context.Context, tx *db.Tx, machine string, generation int64, reports []NativeReport, now time.Time) ([]nativeAuthority, error) {
	reads := &pgx.Batch{}
	reads.Queue(`SELECT pg_advisory_xact_lock(hashtextextended('native-usage:'||$1,0))`, machine)
	// Reports are packed by hour once it is over (756); those of the minutes in this batch must be rows to be compared with.
	minutes := make([]time.Time, len(reports))
	for i, r := range reports {
		minutes[i] = r.IntervalStart
	}
	reads.Queue(`SELECT unpack_bandwidth($1,$2) WHERE EXISTS(SELECT 1 FROM unnest($2::timestamptz[]) minute CROSS JOIN (VALUES (interval '0'),(interval '1 minute')) v(span)
 JOIN bandwidth_packed b ON b.machine_hash=hashtextextended($1,0) AND b.bucket_start=date_trunc('hour',(minute+span) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')`, machine, minutes)
	for _, r := range reports {
		if r.PeerAccountID == "" {
			reads.Queue(`SELECT workspace_id,resource_kind,resource_id,resource_name,machine_name,$4=ANY(capabilities),edge_node_id,resource_route_id,actor_account_id FROM native_usage_authorities WHERE access_session_id=$1 AND machine_id=$2 AND installation_generation=$3 AND retain_until>$5 AND admitted_at<=$6 AND expires_at>=$6 AND ($7<>'edge' OR (edge_node_id<>'' AND ($8='' OR edge_node_id=$8))) FOR SHARE`, r.AccessSessionID, machine, generation, ConsumerCapability(r.Consumer), now, r.IntervalEnd, r.Mode, r.NodeID)
			continue
		}
		// A host-rules stream is attributed like its audit event: by the access decision online descriptors use
		// for the peer the host's native session proved, in the workspace that decides it. The report comes after the bytes:
		// those of a peer who has lost access since are the machine's own workspace's, which cannot say whose they were.
		reads.Queue(`SELECT CASE WHEN p.known THEN d.workspace ELSE coalesce('team:'||m.owner_team_id,'personal:'||m.user_id) END,'machine',m.id,m.alias,m.alias,$1=m.id,'','',CASE WHEN p.known THEN $4::text END
 FROM user_machines m CROSS JOIN paperboat.machine_access_decision($4,m.id,$5,false,NULL) d CROSS JOIN LATERAL (SELECT coalesce(d.reason,'policy') IN ('policy','team_sso_required') AS known) p WHERE m.id=$2 AND m.installation_generation=$3 AND m.deleted_at IS NULL`, r.AccessSessionID, machine, generation, r.PeerAccountID, ConsumerCapability(r.Consumer))
	}
	results := tx.SendBatch(ctx, reads)
	for _, step := range []string{"lock", "unpack"} {
		if _, err := results.Exec(); err != nil {
			return nil, errors.Join(fmt.Errorf("%s native usage: %w", step, err), results.Close())
		}
	}
	authorities := make([]nativeAuthority, len(reports))
	for i := range authorities {
		a := &authorities[i]
		err := results.QueryRow().Scan(&a.workspace, &a.kind, &a.id, &a.name, &a.machineName, &a.allowed, &a.node, &a.route, &a.actor)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, errors.Join(err, results.Close())
		}
	}
	return authorities, results.Close()
}

// nativeNode is the hosting of the relay or edge a report names, and what workspace calls it (else the machine's account does). A machine can observe bytes but cannot disclose an
// arbitrary private operator's identity by naming its node. Scope visibility deliberately survives node retirement and session
// revocation; current placement/readiness is not historical reporting authority.
func nativeNode(ctx context.Context, tx *db.Tx, machine string, generation int64, workspace string, r NativeReport) (node [2]string, err error) {
	err = tx.QueryRow(ctx, `SELECT CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' ELSE 'managed' END,coalesce(paperboat.node_name_v1(n.id,CASE WHEN $5::text LIKE 'team:%' THEN 'team' ELSE 'account' END,split_part($5::text,':',2)),
  paperboat.node_name_v1(n.id,'account',(SELECT user_id FROM user_machines WHERE id=$2 AND installation_generation=$3)),n.id)
 FROM control_tunnel_nodes n LEFT JOIN selfhost_installations i ON i.node_id=n.id
 WHERE n.id=$1 AND (i.id IS NULL OR i.scope_kind='global' OR $4='edge' OR EXISTS(SELECT 1 FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=i.id AND paperboat.selfhost_scope_visible(u.scope_kind,u.scope_id,(SELECT user_id FROM user_machines WHERE id=$2 AND installation_generation=$3))))`, r.NodeID, machine, generation, r.Mode, workspace).Scan(&node[0], &node[1])
	if errors.Is(err, sql.ErrNoRows) {
		return [2]string{"unknown", r.NodeID}, nil
	}
	return node, err
}

// RecordBrowserAttached keeps a browser attachment counted until until (it is still attached);
// RecordBrowserDetached ends it now. Neither changes the authority's expires_at.
func (s *Service) RecordBrowserAttached(ctx context.Context, attachment string, until time.Time) error {
	_, err := s.Store.SQL().ExecContext(ctx, `UPDATE native_usage_authorities SET attached_until=$2 WHERE access_session_id=$1 AND attached_until>now()`, attachment, until)
	return err
}

// RecordBrowserDetached ends the attachment unless a resume extended attached_until past until (the
// value the detaching connection last wrote): then the resumed connection owns it and it stays attached.
func (s *Service) RecordBrowserDetached(ctx context.Context, attachment string, until time.Time) error {
	_, err := s.Store.SQL().ExecContext(ctx, `UPDATE native_usage_authorities SET attached_until=least(attached_until,now()) WHERE access_session_id=$1 AND attached_until<=$2`, attachment, until)
	return err
}

// ResumeBrowserAttached re-attaches a terminal attachment whose edge control connection was cut,
// until until. Only that terminal's attachment through node, still attached at since, qualifies.
func (s *Service) ResumeBrowserAttached(ctx context.Context, attachment, terminal, node string, since, until time.Time) error {
	result, err := s.Store.SQL().ExecContext(ctx, `UPDATE native_usage_authorities SET attached_until=$5 WHERE access_session_id=$1 AND resource_kind='terminal' AND resource_id=$2 AND edge_node_id=$3 AND attached_until>$4`, attachment, terminal, node, since, until)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return cmp.Or(err, ErrDenied)
	}
	return nil
}

// RecordBrowserFlow records a console channel whose bytes are not counted (a machine's file lists, its inspector, a
// recording its owner plays), so the network log can say whose it was. It grants nothing and counts nothing.
func (s *Service) RecordBrowserFlow(ctx context.Context, attachment, machine, node, actor string, expires time.Time) error {
	_, err := s.Store.SQL().ExecContext(ctx, `INSERT INTO native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,edge_node_id,actor_account_id) SELECT $1,m.id,m.installation_generation,coalesce('team:'||m.owner_team_id,'personal:'||m.user_id),'channel',m.id,m.alias,m.alias,ARRAY[]::text[],now(),$3::timestamptz,$3::timestamptz+interval '7 days',$4,nullif($5,'') FROM user_machines m WHERE m.id=$2 ON CONFLICT(access_session_id) DO NOTHING`, attachment, machine, expires, node, actor)
	return err
}

// RecordBrowserChannel records an attachment without a terminal whose bytes count (the machine's Inbox, a shared recording),
// so its edge is told when the workspace is past its allowance. It attributes no use the machine itself reports.
func (s *Service) RecordBrowserChannel(ctx context.Context, attachment, machine, node, actor string, expires time.Time) error {
	_, err := s.Store.SQL().ExecContext(ctx, `INSERT INTO native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,edge_node_id,actor_account_id,attached_until,guest_label) SELECT $1,m.id,m.installation_generation,coalesce('team:'||m.owner_team_id,'personal:'||m.user_id),'machine',m.id,m.alias,m.alias,ARRAY[]::text[],now(),$3::timestamptz,$3::timestamptz+interval '7 days',$4,coalesce(nullif($5,''),m.user_id),$3::timestamptz,CASE WHEN $5='' THEN 'Guest' END FROM user_machines m WHERE m.id=$2 ON CONFLICT(access_session_id) DO NOTHING`, attachment, machine, expires, node, actor)
	return err
}

// RecordBrowserAdmission snapshots the exact issued browser attachment. A
// revoked/deleted grant can still report earlier bytes but cannot grant access.
func (s *Service) RecordBrowserAdmission(ctx context.Context, attachment, machine, terminal, node, actor string, expires time.Time) error {
	result, err := s.Store.SQL().ExecContext(ctx, `INSERT INTO native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,edge_node_id,actor_account_id,attached_until,guest_label) SELECT $1,m.id,m.installation_generation,coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account),'terminal',t.id,coalesce(t.name),m.alias,ARRAY['terminal'],now(),$4::timestamptz,$4::timestamptz+interval '7 days',$5,coalesce(nullif($6,''),t.owner_account),$4::timestamptz,CASE WHEN $6='' THEN coalesce((SELECT nullif(g.display_name,'Guest')||' (guest)' FROM paperboat.browser_terminal_tickets k JOIN paperboat.terminal_guest_sessions g ON g.id=k.guest_session_id WHERE k.guest_session_id IS NOT NULL AND k.edge_attachment_id=$1 LIMIT 1),'Guest') END FROM user_machine_terminal_sessions t JOIN user_machines m ON m.id=t.user_machine_id WHERE t.id=$3 AND m.id=$2 ON CONFLICT(access_session_id) DO NOTHING`, attachment, machine, terminal, expires, node, actor)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrDenied
	}
	return nil
}
