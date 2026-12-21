package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// DiscoveryInterval is the shortest time between two discovery requests for one machine.
const DiscoveryInterval = 30 * time.Second

// discoveryAnswerWait is how long a pending discovery waits for the machine before it reads as failed.
const discoveryAnswerWait = 2 * time.Minute

// discoveryLifetime is how long a finished discovery's neighbours are shown.
const discoveryLifetime = 24 * time.Hour

// probeAnswerWait is how long a host service's common-port check may take before the service stops reading as
// ports_checking and the machine stops being asked.
const probeAnswerWait = 2 * time.Minute

// wakeLifetime is how long a wake request waits for the machine before it is dropped instead of sent.
const wakeLifetime = 10 * time.Minute

// ErrDiscoveryBusy refuses a discovery requested less than DiscoveryInterval after the previous one.
var ErrDiscoveryBusy = errors.New("discovery requested too recently")

// ErrMachineOffline refuses a discovery for a machine that is not online to run it.
var ErrMachineOffline = errors.New("machine is offline")

// ErrNotRequested refuses discovery results nobody asked for (or for an older request).
var ErrNotRequested = errors.New("no discovery is pending")

func seconds(d time.Duration) int { return int(d / time.Second) }

const discoveryTimeoutError = "The machine did not answer within 2 minutes. Check that it is online and runs a current pb, then scan again."

// RequestDiscovery asks an online machine to list its LAN neighbours (ARP/neighbour table and mDNS answers; warm
// also pings its /24 first). Machine managers only, at most once per DiscoveryInterval; a new request replaces the
// pending one.
func (s *Service) RequestDiscovery(ctx context.Context, actor, machine string, warm bool) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		var online, recent bool
		e = tx.QueryRowContext(ctx, `SELECT m.online AND m.state='online',coalesce(d.requested_at>now()-$3::integer*interval '1 second',false) FROM paperboat.user_machines m
 LEFT JOIN paperboat.machine_lan_discoveries d ON d.machine_id=m.id
 WHERE m.id=$1 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND paperboat.machine_management_allowed($2,m.id)`, machine, actor, seconds(DiscoveryInterval)).Scan(&online, &recent)
		switch {
		case machineServiceRowMissing(e):
			return ErrDenied
		case e != nil:
			return e
		case !online:
			return ErrMachineOffline
		case recent:
			return ErrDiscoveryBusy
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO paperboat.machine_lan_discoveries(machine_id,requested_at,requested_by,warm,state) VALUES ($1,now(),$2,$3,'pending')
 ON CONFLICT (machine_id) DO UPDATE SET requested_at=now(),requested_by=EXCLUDED.requested_by,warm=EXCLUDED.warm,state='pending',error=''`, machine, actor, warm); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// Discovered returns a machine's latest discovery to its managers: idle before the first scan, a pending scan the
// machine did not answer within two minutes reads as failed, and neighbours older than 24 hours are dropped. A
// neighbour a host service of the machine targets carries that service's id.
func (s *Service) Discovered(ctx context.Context, actor, machine string) (out wire.Discovery, resultErr error) {
	out = wire.Discovery{State: wire.DiscoveryIdle, Items: []wire.Neighbor{}}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if e != nil {
		return out, e
	}
	defer captureServiceRollback(tx, &resultErr)
	var allowed bool
	if e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.user_machines WHERE id=$1 AND deleted_at IS NULL AND paperboat.machine_management_allowed($2,id))`, machine, actor).Scan(&allowed); e != nil {
		return out, e
	}
	if !allowed {
		return out, ErrDenied
	}
	var requested time.Time
	var finished sql.NullTime
	var items []byte
	var stale bool
	e = tx.QueryRowContext(ctx, `SELECT requested_at,finished_at,warm,state,error,CASE WHEN finished_at>now()-$2::integer*interval '1 second' THEN items ELSE '[]'::jsonb END,
 state='pending' AND requested_at<now()-$3::integer*interval '1 second' FROM paperboat.machine_lan_discoveries WHERE machine_id=$1`,
		machine, seconds(discoveryLifetime), seconds(discoveryAnswerWait)).Scan(&requested, &finished, &out.Warm, &out.State, &out.Error, &items, &stale)
	if machineServiceRowMissing(e) {
		return out, tx.Commit()
	} else if e != nil {
		return out, e
	}
	out.RequestedAt = &requested
	if finished.Valid {
		out.FinishedAt = &finished.Time
	}
	if stale {
		out.State, out.Error = wire.DiscoveryFailed, discoveryTimeoutError
	}
	if e = json.Unmarshal(items, &out.Items); e != nil {
		return out, e
	}
	published, e := hostServicesByTarget(ctx, tx, machine)
	if e != nil {
		return out, e
	}
	for i := range out.Items {
		out.Items[i].PublishedServiceID = published[out.Items[i].IP]
	}
	return out, tx.Commit()
}

func hostServicesByTarget(ctx context.Context, tx *sql.Tx, machine string) (out map[string]string, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT id,target FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='host'`, machine)
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	out = map[string]string{}
	for rows.Next() {
		var id, target string
		if e = rows.Scan(&id, &target); e != nil {
			return nil, e
		}
		out[target] = id
	}
	return out, rows.Err()
}

// RecordDiscovery stores what a machine found for its pending discovery (report validated by
// wire.ValidateDiscoveryReport): the neighbours, or the reason it failed. Results for another request are refused.
func (s *Service) RecordDiscovery(ctx context.Context, machine string, report wire.DiscoveryReport) error {
	items, e := json.Marshal(report.Items)
	if e != nil {
		return e
	}
	result, e := s.DB.ExecContext(ctx, `UPDATE paperboat.machine_lan_discoveries SET state=CASE WHEN $3='' THEN 'done' ELSE 'failed' END,error=$3,
 items=CASE WHEN $3='' THEN $2::jsonb ELSE '[]'::jsonb END,finished_at=now() WHERE machine_id=$1 AND state='pending' AND requested_at=$4`,
		machine, items, report.Error, report.RequestedAt)
	if e != nil {
		return e
	}
	if n, e := result.RowsAffected(); e != nil {
		return e
	} else if n == 0 {
		return ErrNotRequested
	}
	return nil
}

// RecordProbe adds the open ports a machine found on one of its host services (the check it was asked for, by
// requested_at) and ends the check; an error report only ends it. Viewers learn the new ports at once.
func (s *Service) RecordProbe(ctx context.Context, machine string, p wire.ProbeReport) error {
	open := make([]string, len(p.OpenPorts))
	for i, port := range p.OpenPorts {
		open[i] = strconv.Itoa(port)
	}
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		var ports string
		e = tx.QueryRowContext(ctx, `SELECT coalesce(ports,'') FROM paperboat.machine_port_names WHERE id=$1 AND machine_id=$2 AND kind='host' AND ports_check_requested_at=$3`,
			p.ServiceID, machine, p.RequestedAt).Scan(&ports)
		if machineServiceRowMissing(e) {
			return ErrNotRequested
		} else if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET ports=nullif($2,''),ports_check_requested_at=NULL WHERE id=$1`,
			p.ServiceID, unionPorts(ports, strings.Join(open, ","))); e != nil {
			return e
		}
		if e = publishPortNames(ctx, tx, "", workspace.Scope{}, wire.ScopeMachine, machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// LANRequests hands a machine its pending discovery, the host services whose common ports to check, and its wake
// requests: fetching them takes the wake requests over (a request older than wakeLifetime is dropped instead of
// sent). A check stays listed until its result or probeAnswerWait; the machine skips one it is already running.
func (s *Service) LANRequests(ctx context.Context, machine string) (out wire.LANRequests, resultErr error) {
	out.Probes, out.Wakes = []wire.ProbeRequest{}, []wire.WakeRequest{}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if e != nil {
		return out, e
	}
	defer captureServiceRollback(tx, &resultErr)
	var d wire.DiscoveryRequest
	e = tx.QueryRowContext(ctx, `SELECT requested_at,warm FROM paperboat.machine_lan_discoveries WHERE machine_id=$1 AND state='pending' AND requested_at>now()-$2::integer*interval '1 second'`,
		machine, seconds(discoveryAnswerWait)).Scan(&d.RequestedAt, &d.Warm)
	if e == nil {
		out.Discovery = &d
	} else if !machineServiceRowMissing(e) {
		return out, e
	}
	probes, e := tx.QueryContext(ctx, `SELECT id,target,ports_check_requested_at FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='host'
 AND ports_check_requested_at>now()-$2::integer*interval '1 second' ORDER BY id`, machine, seconds(probeAnswerWait))
	if e != nil {
		return out, e
	}
	for probes.Next() {
		var p wire.ProbeRequest
		if e = probes.Scan(&p.ServiceID, &p.Target, &p.RequestedAt); e != nil {
			return out, withServiceCleanupFailure(e, probes.Close())
		}
		out.Probes = append(out.Probes, p)
	}
	if e = withServiceCleanupFailure(probes.Err(), probes.Close()); e != nil {
		return out, e
	}
	rows, e := tx.QueryContext(ctx, `WITH taken AS (DELETE FROM paperboat.machine_lan_wakes WHERE machine_id=$1 RETURNING service_id,requested_at)
SELECT n.id,n.mac::text,n.target FROM taken JOIN paperboat.machine_port_names n ON n.id=taken.service_id
WHERE taken.requested_at>now()-$2::integer*interval '1 second' AND n.kind='host' AND n.mac IS NOT NULL ORDER BY n.id`, machine, seconds(wakeLifetime))
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var w wire.WakeRequest
		if e = rows.Scan(&w.ServiceID, &w.MAC, &w.Target); e != nil {
			return out, withServiceCleanupFailure(e, rows.Close())
		}
		out.Wakes = append(out.Wakes, w)
	}
	if e = withServiceCleanupFailure(rows.Err(), rows.Close()); e != nil {
		return out, e
	}
	return out, tx.Commit()
}

// ExitNodeOffered reports whether a machine is offered as an exit node, to its managers.
func (s *Service) ExitNodeOffered(ctx context.Context, actor, machine string) (bool, error) {
	return exitNodeOffered(ctx, s.DB, actor, machine)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func exitNodeOffered(ctx context.Context, q rowQuerier, actor, machine string) (bool, error) {
	var offered bool
	e := q.QueryRowContext(ctx, `SELECT exit_node_offered FROM paperboat.user_machines WHERE id=$1 AND deleted_at IS NULL AND revoked_at IS NULL AND paperboat.machine_management_allowed($2,id)`, machine, actor).Scan(&offered)
	if machineServiceRowMissing(e) {
		return false, ErrDenied
	}
	return offered, e
}

// SetExitNode offers a machine as an exit node or stops offering it (machine managers), and tells every daemon
// that lists the machine.
func (s *Service) SetExitNode(ctx context.Context, actor, machine string, offered bool) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		result, e := tx.ExecContext(ctx, `UPDATE paperboat.user_machines SET exit_node_offered=$3 WHERE id=$1 AND deleted_at IS NULL AND revoked_at IS NULL
 AND paperboat.machine_management_allowed($2,id) AND exit_node_offered<>$3`, machine, actor, offered)
		if e != nil {
			return e
		}
		if n, e := result.RowsAffected(); e != nil {
			return e
		} else if n == 0 {
			// Unchanged, or not a manager: tell them apart without a second write.
			if _, e = exitNodeOffered(ctx, tx, actor, machine); e != nil {
				return e
			}
			return tx.Commit()
		}
		if e = publishPortNames(ctx, tx, actor, workspace.Scope{}, wire.ScopeMachine, machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// viewerLAN returns, for the listed machines, the host and subnet services the viewer may reach
// (viewerMayReachService) and whether each machine is an exit node the viewer may use (viewerMayUseExitNode).
func viewerLAN(ctx context.Context, tx *sql.Tx, actor string, machines []string) (lan map[string][]wire.LANService, exits map[string]bool, resultErr error) {
	lan, exits = map[string][]wire.LANService{}, map[string]bool{}
	if len(machines) == 0 {
		return lan, exits, nil
	}
	encoded, e := json.Marshal(machines)
	if e != nil {
		return nil, nil, e
	}
	rows, e := tx.QueryContext(ctx, `SELECT m.id,m.user_id,m.exit_node_offered,coalesce(t.owner_account,m.user_id),coalesce(n.id,''),coalesce(n.name,''),coalesce(n.kind,''),
 coalesce(n.target,''),coalesce(n.ports,''),coalesce(host(n.address),''),coalesce(n.created_by,'')
FROM paperboat.user_machines m LEFT JOIN paperboat.teams t ON t.team_id=m.owner_team_id
 LEFT JOIN paperboat.machine_port_names n ON n.machine_id=m.id AND n.kind<>'port'
WHERE m.id IN (SELECT jsonb_array_elements_text($1::jsonb)) ORDER BY m.id,n.name`, encoded)
	if e != nil {
		return nil, nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var machine, owner, workspaceOwner, createdBy string
		var offered bool
		var l wire.LANService
		if e = rows.Scan(&machine, &owner, &offered, &workspaceOwner, &l.ID, &l.Name, &l.Kind, &l.Target, &l.Ports, &l.Address, &createdBy); e != nil {
			return nil, nil, e
		}
		if _, seen := exits[machine]; !seen {
			if exits[machine], e = viewerMayUseExitNode(ctx, tx, actor, owner); e != nil {
				return nil, nil, e
			}
			exits[machine] = exits[machine] && offered
		}
		if l.ID == "" {
			continue
		}
		ok, e := viewerMayReachService(ctx, tx, actor, serviceReach{ID: l.ID, Kind: l.Kind, MachineID: machine, CreatedBy: createdBy, WorkspaceOwner: workspaceOwner})
		if e != nil {
			return nil, nil, e
		}
		if ok {
			lan[machine] = append(lan[machine], l)
		}
	}
	return lan, exits, rows.Err()
}
