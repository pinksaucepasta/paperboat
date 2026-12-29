package machineservices

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

// subnetProbeWait is probeAnswerWait for the hosts of a subnet: a scan can find hundreds at once.
const subnetProbeWait = 15 * time.Minute

// probesPerFetch bounds the port checks one fetch hands out; the machine fetches again until none is left.
const probesPerFetch = 32

// wakeLifetime is how long a wake request waits for the machine before it is dropped instead of sent.
const wakeLifetime = 10 * time.Minute

// ErrDiscoveryBusy refuses a discovery requested less than DiscoveryInterval after the previous one.
var ErrDiscoveryBusy = errors.New("discovery requested too recently")

// ErrMachineOffline refuses a discovery or a wake for a machine that is not online to run it.
var ErrMachineOffline = errors.New("machine is offline")

// ErrNotRequested refuses discovery results nobody asked for (or for an older request).
var ErrNotRequested = errors.New("no discovery is pending")

func seconds(d time.Duration) int { return int(d / time.Second) }

const discoveryTimeoutError = "The machine did not answer within 2 minutes. Check that it is online and runs a current pb, then scan again."

// RequestDiscovery asks an online machine to list its LAN neighbours (ARP/neighbour table and mDNS answers; warm
// also pings its /24 first). Machine managers only, at most once per DiscoveryInterval: a scan that recent answers the
// request when it did as much (publishing a subnet starts a warm one), else it is refused. A new request replaces the
// pending one.
func (s *Service) RequestDiscovery(ctx context.Context, actor, machine string, warm bool) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		var online, recent, answers bool
		e = tx.QueryRowContext(ctx, `SELECT m.online AND m.state='online',coalesce(d.requested_at>now()-$3::integer*interval '1 second',false),
 coalesce(d.state<>'failed' AND (d.warm OR NOT $4),false) FROM paperboat.user_machines m
 LEFT JOIN paperboat.machine_lan_discoveries d ON d.machine_id=m.id
 WHERE m.id=$1 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND paperboat.machine_management_allowed($2,m.id)`, machine, actor, seconds(DiscoveryInterval), warm).Scan(&online, &recent, &answers)
		switch {
		case machineServiceRowMissing(e):
			return ErrDenied
		case e != nil:
			return e
		case !online:
			return ErrMachineOffline
		case recent && answers:
			return nil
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
		service := published[out.Items[i].IP]
		out.Items[i].PublishedServiceID, out.Items[i].Name = service.id, cmp.Or(service.name, wire.ShownName(out.Items[i]))
	}
	return out, tx.Commit()
}

type namedService struct{ id, name string }

func hostServicesByTarget(ctx context.Context, tx *sql.Tx, machine string) (out map[string]namedService, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT id,name,target FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='host' AND NOT elsewhere`, machine)
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	out = map[string]namedService{}
	for rows.Next() {
		var service namedService
		var target string
		if e = rows.Scan(&service.id, &service.name, &target); e != nil {
			return nil, e
		}
		out[target] = service
	}
	return out, rows.Err()
}

// RecordDiscovery stores what a machine found for its pending discovery (report validated by
// wire.ValidateDiscoveryReport): the neighbours, or the reason it failed. Results for another request are refused.
func (s *Service) RecordDiscovery(ctx context.Context, machine string, report wire.DiscoveryReport) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		if e = keepNamesTx(ctx, tx, machine, report.Items); e != nil {
			return e
		}
		items, e := json.Marshal(report.Items)
		if e != nil {
			return e
		}
		var warm bool
		e = tx.QueryRowContext(ctx, `UPDATE paperboat.machine_lan_discoveries SET state=CASE WHEN $3='' THEN 'done' ELSE 'failed' END,error=$3,
 items=CASE WHEN $3='' THEN $2::jsonb ELSE '[]'::jsonb END,finished_at=now() WHERE machine_id=$1 AND state='pending' AND requested_at=$4 RETURNING warm`,
			machine, items, report.Error, report.RequestedAt).Scan(&warm)
		if machineServiceRowMissing(e) {
			return ErrNotRequested
		} else if e != nil {
			return e
		}
		if report.Error == "" {
			if e = learnScannedMACs(ctx, tx, machine, items); e != nil {
				return e
			}
		}
		subnets, e := subnetServicesTx(ctx, tx, machine)
		if e != nil {
			return e
		}
		added := false
		for _, id := range subnets {
			more, e := addSubnetHostsTx(ctx, tx, id, report.Items, true)
			if e != nil {
				return e
			}
			added = added || more
		}
		if report.Error == "" {
			if e = learnHostMACsTx(ctx, tx, machine, items); e != nil {
				return e
			}
		}
		if report.Error == "" && warm { // only a complete scan says who is gone
			changed, e := presenceTx(ctx, tx, machine, items, wire.Sighting{Complete: true})
			if e != nil {
				return e
			}
			added = added || changed
		}
		if added {
			if e = publishSubnetHostsTx(ctx, tx, machine); e != nil {
				return e
			}
		}
		return tx.Commit()
	})
}

// learnScannedMACs gives the machine's host services that have no MAC the one a scan saw at their address.
func learnScannedMACs(ctx context.Context, tx *sql.Tx, machine string, items []byte) error {
	result, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names n SET mac=(i->>'mac')::macaddr FROM jsonb_array_elements($2::jsonb) i
 WHERE n.machine_id=$1 AND n.kind='host' AND NOT n.elsewhere AND n.mac IS NULL AND n.target=i->>'ip' AND coalesce(i->>'mac','')<>''`, machine, items)
	if e != nil {
		return e
	}
	if n, e := result.RowsAffected(); e != nil || n == 0 {
		return e
	}
	return publishPortNames(ctx, tx, "", workspace.Scope{}, wire.ScopeMachine, machine)
}

// RecordMAC stores the MAC the publishing machine saw at a host service's target, when the service has none.
func (s *Service) RecordMAC(ctx context.Context, machine string, l wire.LearnedMAC) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		result, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET mac=coalesce(mac,$4::macaddr) WHERE id=$1 AND machine_id=$2 AND kind='host' AND target=$3`,
			l.ServiceID, machine, l.Target, l.MAC)
		if e != nil {
			return e
		}
		if n, e := result.RowsAffected(); e != nil {
			return e
		} else if n == 0 {
			return ErrNotRequested
		}
		if e = publishPortNames(ctx, tx, "", workspace.Scope{}, wire.ScopeMachine, machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// RecordProbe takes in one check of a device's ports (the common ones it was asked for, by requested_at, or all of
// them) and ends it; an error report only ends it. Viewers learn the new ports at once.
func (s *Service) RecordProbe(ctx context.Context, machine string, p wire.ProbeReport) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		changed, e := recordProbeTx(ctx, tx, machine, p)
		if e != nil {
			return e
		}
		if p.Full { // the machine fetches the next one
			if _, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, machine); e != nil {
				return e
			}
		}
		if changed || !p.Full { // a common-port check also ends ports_checking
			if e = publishPortNames(ctx, tx, "", workspace.Scope{}, wire.ScopeMachine, machine); e != nil {
				return e
			}
		}
		return tx.Commit()
	})
}

// macsPerFetch bounds the host services a machine is asked to learn the MAC of.
const macsPerFetch = 64

// LANRequests hands a machine its pending discovery, the host services whose common ports to check, those whose MAC is
// unknown, and its wake requests: fetching them takes the wake requests over (a request older than wakeLifetime is dropped instead of
// sent). A check stays listed until its result or probeAnswerWait; the machine skips one it is already running.
func (s *Service) LANRequests(ctx context.Context, machine string) (out wire.LANRequests, resultErr error) {
	out.Probes, out.Wakes, out.MACs = []wire.ProbeRequest{}, []wire.WakeRequest{}, []wire.MACRequest{}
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
	probes, e := tx.QueryContext(ctx, `SELECT id,target,ports_check_requested_at FROM (SELECT 0 AS o,id,target,ports_check_requested_at FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='host' AND NOT elsewhere
 AND ports_check_requested_at>now()-$2::integer*interval '1 second'
 UNION ALL SELECT 1,n.id,host(h.ip),h.ports_check_requested_at FROM paperboat.machine_subnet_hosts h JOIN paperboat.machine_port_names n ON n.id=h.service_id
 WHERE n.machine_id=$1 AND NOT n.elsewhere AND h.ports_check_requested_at>now()-$3::integer*interval '1 second') p ORDER BY o,ports_check_requested_at,id,target LIMIT $4`,
		machine, seconds(probeAnswerWait), seconds(subnetProbeWait), probesPerFetch)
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
	if out.MACs, e = unknownMACs(ctx, tx, machine); e != nil {
		return out, e
	}
	if out.Wakes, e = takeWakes(ctx, tx, machine); e != nil {
		return out, e
	}
	if out.Watch, e = watchedTx(ctx, tx, machine); e != nil {
		return out, e
	}
	if out.Check, e = nextCheckTx(ctx, tx, machine); e != nil {
		return out, e
	}
	return out, tx.Commit()
}

// takeWakes hands the machine the wake requests it has not taken yet; one older than wakeLifetime is never sent.
func takeWakes(ctx context.Context, tx *sql.Tx, machine string) (out []wire.WakeRequest, resultErr error) {
	rows, e := tx.QueryContext(ctx, `WITH taken AS (UPDATE paperboat.machine_lan_wakes SET taken=true
 WHERE machine_id=$1 AND NOT taken AND requested_at>now()-$2::integer*interval '1 second' RETURNING service_id,requested_at)
SELECT n.id,n.mac::text,n.target,coalesce(n.ports,''),taken.requested_at FROM taken JOIN paperboat.machine_port_names n ON n.id=taken.service_id
WHERE n.kind='host' AND n.mac IS NOT NULL ORDER BY n.id`, machine, seconds(wakeLifetime))
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	out = []wire.WakeRequest{}
	for rows.Next() {
		var w wire.WakeRequest
		var ports string
		if e = rows.Scan(&w.ServiceID, &w.MAC, &w.Target, &ports, &w.RequestedAt); e != nil {
			return nil, e
		}
		w.Ports = wire.FirstTCPPorts(ports, wire.MaxWakePorts)
		out = append(out, w)
	}
	return out, rows.Err()
}

// RecordWake stores what became of a wake request the machine took, and shows it to viewers.
func (s *Service) RecordWake(ctx context.Context, machine string, w wire.WakeReport) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		result, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_lan_wakes SET answered=CASE WHEN $4='' THEN $5::boolean END,error=$4
 WHERE service_id=$1 AND machine_id=$2 AND requested_at=$3 AND taken AND answered IS NULL AND error=''`, w.ServiceID, machine, w.RequestedAt, w.Error, w.Answered)
		if e != nil {
			return e
		}
		if n, e := result.RowsAffected(); e != nil {
			return e
		} else if n == 0 {
			return ErrNotRequested
		}
		if e = publishPortNames(ctx, tx, "", workspace.Scope{}, wire.ScopeMachine, machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

func unknownMACs(ctx context.Context, tx *sql.Tx, machine string) (out []wire.MACRequest, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT id,target FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='host' AND NOT elsewhere AND mac IS NULL ORDER BY id LIMIT $2`, machine, macsPerFetch)
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	out = []wire.MACRequest{}
	for rows.Next() {
		var m wire.MACRequest
		if e = rows.Scan(&m.ServiceID, &m.Target); e != nil {
			return nil, e
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ExitNodeOffered reports whether a machine is offered as an exit node in scope, to its managers.
func (s *Service) ExitNodeOffered(ctx context.Context, actor string, scope workspace.Scope, machine string) (bool, error) {
	return exitNodeOffered(ctx, s.DB, actor, scope, machine)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// exitWorkspace is machine $1 and the workspace (w.team, NULL for Personal) where its manager $2 may offer it: team $3, or with
// "" Personal. With $4, no workspace selected, it is the one the machine lives in. No row: not a manager, or not in that workspace.
const exitWorkspace = `paperboat.user_machines m CROSS JOIN LATERAL (SELECT CASE WHEN $4::boolean THEN m.owner_team_id ELSE nullif($3::text,'') END AS team) w
 WHERE m.id=$1 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND paperboat.machine_management_allowed($2,m.id)
 AND CASE WHEN w.team IS NULL THEN m.owner_team_id IS NULL ELSE EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b
  WHERE b.team_id=w.team AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active) END`

func exitNodeOffered(ctx context.Context, q rowQuerier, actor string, scope workspace.Scope, machine string) (bool, error) {
	var offered bool
	e := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.machine_exit_offers o WHERE o.machine_id=m.id AND o.team_id IS NOT DISTINCT FROM w.team) FROM `+exitWorkspace,
		machine, actor, scope.TeamID, scope.ID == "").Scan(&offered)
	if machineServiceRowMissing(e) {
		return false, ErrDenied
	}
	return offered, e
}

// SetExitNode offers a machine as an exit node in one workspace or stops offering it there (machine managers), and tells
// every daemon that lists the machine.
func (s *Service) SetExitNode(ctx context.Context, actor string, scope workspace.Scope, machine string, offered bool) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		change := `DELETE FROM paperboat.machine_exit_offers o USING (SELECT m.id,w.team FROM ` + exitWorkspace + `) h WHERE o.machine_id=h.id AND o.team_id IS NOT DISTINCT FROM h.team`
		if offered {
			change = `INSERT INTO paperboat.machine_exit_offers(machine_id,team_id) SELECT m.id,w.team FROM ` + exitWorkspace + ` ON CONFLICT DO NOTHING`
		}
		result, e := tx.ExecContext(ctx, change, machine, actor, scope.TeamID, scope.ID == "")
		if e != nil {
			return e
		}
		if n, e := result.RowsAffected(); e != nil {
			return e
		} else if n == 0 {
			// Unchanged, or not a manager: tell them apart without a second write.
			if _, e = exitNodeOffered(ctx, tx, actor, scope, machine); e != nil {
				return e
			}
			return tx.Commit()
		}
		event := "machine.exit_node_withdrawn"
		if offered {
			event = "machine.exit_node_offered"
		}
		if e = recordMachine(ctx, tx, actor, event, machine); e != nil {
			return e
		}
		if e = publishPortNames(ctx, tx, actor, workspace.Scope{}, wire.ScopeMachine, machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// blockedServices names the machines' services a deny rule keeps the viewer from.
func blockedServices(ctx context.Context, tx *sql.Tx, actor string, machines []string) (map[string][]string, error) {
	var raw []byte
	if e := tx.QueryRowContext(ctx, `SELECT coalesce(json_object_agg(machine,names),'{}') FROM (SELECT machine,json_agg(name ORDER BY name) AS names
 FROM paperboat.viewer_blocked_services($1,$2::text[]) GROUP BY machine) b`, actor, machines).Scan(&raw); e != nil {
		return nil, e
	}
	out := map[string][]string{}
	return out, json.Unmarshal(raw, &out)
}

// viewerLAN returns, for the listed machines, the host, subnet and host_port services the viewer may reach (with the hosts of a
// subnet that have an address and that they may reach; the ones in the machine's network now first, as a client takes the first of
// two subnets that hold an address) and the workspaces where each machine is an exit node the viewer may use.
func viewerLAN(ctx context.Context, tx *sql.Tx, actor string, machines []string) (lan map[string][]wire.LANService, exits map[string][]string, resultErr error) {
	lan, exits = map[string][]wire.LANService{}, map[string][]string{}
	if len(machines) == 0 {
		return lan, exits, nil
	}
	encoded, e := json.Marshal(machines)
	if e != nil {
		return nil, nil, e
	}
	rows, e := tx.QueryContext(ctx, `WITH m AS MATERIALIZED (SELECT id,alias,(SELECT jsonb_agg(coalesce(a.team_id,'personal') ORDER BY a.team_id NULLS FIRST) FROM paperboat.machine_exit_authorities($2,id) a) AS exits
 FROM paperboat.user_machines WHERE id IN (SELECT jsonb_array_elements_text($1::jsonb)))
SELECT m.id,coalesce(m.exits,'[]'::jsonb),coalesce(n.id,''),coalesce(n.name,''),coalesce(n.kind,''),coalesce(n.scope,''),coalesce(n.port,0),m.alias,coalesce(n.device,''),coalesce(n.device_scope,''),coalesce(n.target,''),coalesce(n.ports,''),coalesce(host(n.address),''),
 coalesce((SELECT jsonb_agg(jsonb_build_object('ip',host(h.ip),'address',host(h.address),'ports',coalesce(h.ports,''),'name',`+shownHostName+`,
  'ports_checking',coalesce(h.ports_check_requested_at>now()-$3::integer*interval '1 second',false)) ORDER BY h.ip) FROM paperboat.viewer_subnet_hosts($2,n.id) v JOIN paperboat.machine_subnet_hosts h ON h.service_id=n.id AND h.ip=v.found),'[]'::jsonb),coalesce(n.workspaces,'[]'::jsonb)
FROM m LEFT JOIN LATERAL (SELECT p.*,(SELECT jsonb_agg(coalesce(w.team,'personal') ORDER BY w.team NULLS FIRST) FROM (SELECT NULL::text AS team
  UNION ALL SELECT b.team_id FROM paperboat.team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=p.machine_id AND b.active) w
  WHERE paperboat.service_reach_allowed($2,w.team,p.id,NULL)) AS workspaces,d.name AS device,d.scope AS device_scope
 FROM paperboat.machine_port_names p LEFT JOIN paperboat.machine_port_names d ON d.id=p.device_id WHERE p.machine_id=m.id AND p.kind<>'port' OFFSET 0) n ON n.workspaces IS NOT NULL
WHERE m.exits IS NOT NULL OR n.id IS NOT NULL ORDER BY m.id,n.elsewhere,n.name`, encoded, actor, seconds(subnetProbeWait))
	if e != nil {
		return nil, nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var machine, nameScope, alias, device, deviceScope string
		var l wire.LANService
		var exit, hosts, workspaces []byte
		if e = rows.Scan(&machine, &exit, &l.ID, &l.Name, &l.Kind, &nameScope, &l.Port, &alias, &device, &deviceScope, &l.Target, &l.Ports, &l.Address, &hosts, &workspaces); e != nil {
			return nil, nil, e
		}
		var offeredIn []string
		if e = json.Unmarshal(exit, &offeredIn); e != nil {
			return nil, nil, e
		}
		exits[machine] = offeredIn
		if l.ID == "" {
			continue
		}
		if e = errors.Join(json.Unmarshal(hosts, &l.Hosts), json.Unmarshal(workspaces, &l.Workspaces)); e != nil {
			return nil, nil, e
		}
		under := []string{strings.ToLower(alias)}
		if device != "" {
			under = wire.ServiceNames(device, deviceScope, under)
		}
		l.Names = wire.ServiceNames(l.Name, nameScope, under)
		if len(l.Hosts) == 0 {
			l.Hosts = nil
		}
		lan[machine] = append(lan[machine], l)
	}
	return lan, exits, rows.Err()
}
