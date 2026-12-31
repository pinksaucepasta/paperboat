package machineservices

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// ErrNameIsMachine refuses a top-level name equal to a machine's name: <name>.<domain> already opens that machine.
var ErrNameIsMachine = errors.New("top-level name is a machine name")

// ErrServiceNotFound means there is no such service in the selected workspace.
var ErrServiceNotFound = errors.New("service not found")

// ErrServiceLimit refuses a new service when the workspace already has MaxWorkspaceServices of them.
var ErrServiceLimit = errors.New("workspace service limit reached")

// ErrPublishDenied refuses a machine manager whom a workspace policy deny rule (action publish_service) forbids
// publishing on the machine. ErrDenied means the actor does not manage the machine.
var ErrPublishDenied = errors.New("publishing services is denied by policy")

// ErrNoMAC refuses waking a service that is not a host service whose MAC its machine has learned.
var ErrNoMAC = errors.New("service has no MAC address")

// NameTakenError refuses a name that a machine (ErrNameIsMachine) has, or that the machine (or the workspace, for all-machines
// and top-level names) already uses
// for another service: publish never moves a name to a different kind or target.
type NameTakenError struct {
	Name, Kind, Target string
	Port               int
	Ports              string // the holder's ports (publishing the same service again adds to them)
	Hidden             bool   // the request's API token may not see it
}

// Error says what has the name, as machinealias.TakenError does for a machine's.
func (e *NameTakenError) Error() string {
	by := machinealias.Service
	if errors.Is(e, ErrNameIsMachine) {
		by = machinealias.Machine
	}
	if e.Hidden {
		by = ""
	}
	return (&machinealias.TakenError{Name: e.Name, By: by}).Error()
}

// Is reports the holder as a machine.
func (e *NameTakenError) Is(target error) bool {
	return target == ErrNameIsMachine && e.Kind == machinealias.Machine
}

// Holder names the service that has the name: "port 8080", "host 192.168.1.10", "subnet 10.0.0.0/24",
// "port 8000 of 192.168.1.10".
func (e *NameTakenError) Holder() string {
	switch e.Kind {
	case wire.KindPort:
		return "port " + strconv.Itoa(e.Port)
	case wire.KindHostPort:
		return "port " + strconv.Itoa(e.Port) + " of " + e.Target
	}
	return e.Kind + " " + e.Target
}

// MaxWorkspaceServices bounds the services of one workspace (every kind and scope together).
func MaxWorkspaceServices() int { return limits.Teams().PortNames }

// workspaceMachines selects the machines in a workspace ($1 actor, $2 team or ”): the actor's personal machines, or the
// team's own and the ones shared into it.
const workspaceMachines = `SELECT m.id,m.alias FROM paperboat.user_machines m WHERE m.deleted_at IS NULL AND m.revoked_at IS NULL
 AND CASE WHEN $2='' THEN m.user_id=$1 AND m.owner_team_id IS NULL ELSE EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b
  WHERE b.team_id=$2 AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active AND (m.owner_team_id=$2 OR m.owner_team_id IS NULL AND b.owner_account=m.user_id)) END`

// inWorkspace is a service (n) of the selected workspace ($1 actor, $2 team or ”).
const inWorkspace = `CASE WHEN $2='' THEN n.owner_account_id=$1 ELSE n.owner_team_id=$2 END`

// insertServiceSQL stores a validated service of a machine ($1 name, $2 port or 0, $3 machine, $4 creator, $5 kind,
// $6 target, $7 ports, $8 scope, $9 the team it is published in, else the creator's Personal, $10 and $11 the host or subnet service a host_port stands on): a host service gets the workspace's next client address, the MAC that
// discovery saw at its address in the last 24 hours, and a common-port check by the machine (the caller moves the
// machine's lan_requests topic).
const insertServiceSQL = `INSERT INTO paperboat.machine_port_names(scope,owner_account_id,owner_team_id,name,port,machine_id,created_by,kind,target,ports,address,device_id,network_id,ports_check_requested_at,mac,network,elsewhere)
 VALUES ($8,CASE WHEN $9='' THEN $4 END,nullif($9,''),$1,nullif($2::integer,0),$3,$4,$5,nullif($6,''),nullif($7,''),
 CASE WHEN $5='host' THEN (SELECT f.address FROM paperboat.take_service_addresses(nullif($9,''),$4,1) f) END,nullif($10,''),nullif($11,''),CASE WHEN $5='host' THEN now() END,
 CASE WHEN $5='host' THEN (SELECT (i->>'mac')::macaddr FROM paperboat.machine_lan_discoveries d, jsonb_array_elements(d.items) i
  WHERE d.machine_id=$3 AND d.finished_at>now()-interval '24 hours' AND i->>'ip'=$6 AND i->>'mac' IS NOT NULL LIMIT 1) END,
 (SELECT o.network FROM paperboat.machine_port_names o WHERE o.id=coalesce(nullif($10,''),nullif($11,''))),
 coalesce((SELECT o.elsewhere FROM paperboat.machine_port_names o WHERE o.id=coalesce(nullif($10,''),nullif($11,''))),false))`

// serviceSelect lists services: one by id ($4, already authorized by the caller), or a page of the selected
// workspace's ($1 actor, $2 team), optionally of one machine ($5) and matching $6 in the name, fqdn ($11 the domain),
// target or machine alias, ordered by
// machine alias, name and scope, then id; $7/$8 are the previous page's last key and id, $3 the limit, $9 the offset.
// Owners, admins and a machine's managers (seen) see every service; another member sees the ones they reach,
// and an all-machines or top-level name when they reach its port on a machine of the workspace.
// A scoped API token ($13) sees the services its scope covers. $14 filters by kind when non-empty. total counts every match; $10 is how long a host's common-port check may run (probeAnswerWait, seconds).
const serviceSelect = `WITH ws AS (` + workspaceMachines + `),
seen AS MATERIALIZED (SELECT id FROM ws WHERE $4='' AND EXISTS(SELECT 1 FROM paperboat.machine_port_names n WHERE n.machine_id=ws.id)
 AND ($2='' OR $12 OR paperboat.machine_upkeep_allowed($1,ws.id))),
base AS (SELECT n.*,coalesce(m.alias,'') AS alias,coalesce(m.alias,'')||' '||n.name||' '||n.scope AS k,
 coalesce(o.id,'') AS on_id,coalesce(o.name,'') AS on_name,coalesce(o.kind,'') AS on_kind,coalesce(o.scope,'') AS on_scope
 FROM paperboat.machine_port_names n LEFT JOIN paperboat.user_machines m ON m.id=n.machine_id
  LEFT JOIN paperboat.machine_port_names o ON o.id=coalesce(n.device_id,n.network_id)
 WHERE CASE WHEN $4<>'' THEN n.id=$4 ELSE ` + inWorkspace + ` AND (n.scope<>'machine' OR n.machine_id IN (SELECT id FROM ws))
  AND ($2='' OR $12 OR n.machine_id IN (SELECT id FROM seen)
   OR CASE WHEN n.machine_id IS NULL THEN EXISTS(SELECT 1 FROM ws WHERE EXISTS(SELECT 1 FROM paperboat.machine_service_authorities($1,ws.id,n.port)))
   WHEN n.kind='port' THEN EXISTS(SELECT 1 FROM paperboat.machine_service_authorities($1,n.machine_id,n.port))
   ELSE paperboat.viewer_reaches_service($1,n.id) END) AND ($5='' OR n.machine_id=$5)
  AND ($14='' OR n.kind=$14)
  AND ($6='' OR strpos(n.name||'.'||CASE WHEN n.device_id IS NULL THEN '' ELSE o.name||'.' END||coalesce(m.alias,'')||'.'||$11||' '||n.name||'.'||$11||' '||coalesce(n.target,'')||' '||coalesce(m.alias,''),lower($6))>0) END
  AND ($13::text IS NULL OR paperboat.api_token_scope_sees_item($13,'service',n.id))),
counted AS (SELECT base.*,count(*) OVER () AS total FROM base)
SELECT c.id,coalesce(c.machine_id,''),c.alias,c.name,c.kind,c.scope,coalesce(c.port,0),coalesce(c.target,''),coalesce(c.ports,''),
 coalesce(c.ports_check_requested_at>now()-$10::integer*interval '1 second',false),coalesce(host(c.address),''),coalesce(c.mac::text,''),c.created_by,coalesce(u.display_name,''),c.created_at,
 c.machine_id IS NOT NULL AND paperboat.machine_management_allowed($1,c.machine_id),
 c.kind='port' AND c.scope='machine' AND paperboat.machine_upkeep_allowed($1,c.machine_id),c.kind<>'port' AND paperboat.viewer_reaches_service($1,c.id),
 CASE WHEN c.kind='subnet' THEN (SELECT count(*) FROM paperboat.subnet_devices(c.id,$1,$2<>'',$12,$13)) ELSE 0 END,
 (SELECT count(*) FROM paperboat.machine_port_names a WHERE a.device_id=c.id)+(SELECT count(*) FROM paperboat.machine_port_names a WHERE a.network_id=c.id),
 c.on_id,c.on_name,c.on_kind,c.on_scope,c.k,c.total,
 CASE WHEN w.error<>'' THEN 'not_sent' WHEN w.answered THEN 'on' WHEN NOT w.answered THEN 'no_answer'
  WHEN NOT w.taken AND w.requested_at<now()-interval '30 seconds' THEN 'not_sent' WHEN w.requested_at>now()-interval '3 minutes' THEN 'waiting' ELSE '' END,
 w.requested_at,coalesce(w.error,''),c.gone_at,c.ports_more,c.elsewhere
FROM counted c LEFT JOIN paperboat.users u ON u.id=c.created_by
 LEFT JOIN paperboat.machine_lan_wakes w ON w.service_id=c.id AND w.requested_at>now()-interval '10 minutes'
WHERE $7='' OR (c.k,c.id)>($8::text,$7::text)
ORDER BY c.k,c.id LIMIT $3 OFFSET $9`

// ServiceQuery selects a page of ListServices.
type ServiceQuery struct {
	MachineID, Kind, Q string
	Limit, Offset      int
	AfterKey, After    string
}

// ServicePage is one page of ListServices; NextKey/NextID continue it when More.
type ServicePage struct {
	Items           []wire.Service
	Total           int
	More            bool
	NextKey, NextID string
}

// The SQL functions that say who may change what on a machine: manages is all of it, maintains only looking after it (the
// policy action machine_manage gives a team's machine to others than its owner and admins).
const (
	manages   = "paperboat.machine_management_allowed"
	maintains = "paperboat.machine_upkeep_allowed"
)

// publishServiceAllowedTx allows the actor to publish services of the selected workspace on a machine in it: its manager
// (else ErrDenied; publishing opens the service to everybody a rule on all services covers) whom no deny of that
// workspace's policy takes it from (else ErrPublishDenied).
func publishServiceAllowedTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, machine string) error {
	if e := allowedInWorkspaceTx(ctx, tx, actor, scope, machine, manages); e != nil {
		return e
	}
	var denied bool
	e := tx.QueryRowContext(ctx, `SELECT paperboat.machine_publish_service_denied($1,nullif($2,''),$3)`, actor, scope.TeamID, machine).Scan(&denied)
	if e == nil && denied {
		e = ErrPublishDenied
	}
	return e
}

// allowedInWorkspaceTx: the machine is in the selected workspace and the actor has right (manages or maintains) there, else
// ErrDenied.
func allowedInWorkspaceTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, machine, right string) error {
	var allowed bool
	e := tx.QueryRowContext(ctx, `WITH ws AS (`+workspaceMachines+`) SELECT EXISTS(SELECT 1 FROM ws WHERE id=$3) AND `+right+`($1,$3)`,
		actor, scope.TeamID, machine).Scan(&allowed)
	if e == nil && !allowed {
		e = ErrDenied
	}
	return e
}

// listedService is one serviceSelect row: the record and its page key.
type listedService struct {
	wire.Service
	key string
}

// validateWorkspace checks a selected team as every other setting of it does (workspace.Validate): not suspended, and a
// recent SSO sign-in where the team requires one. It runs before the caller's transaction.
func (s *Service) validateWorkspace(ctx context.Context, actor string, scope workspace.Scope) error {
	if scope.TeamID == "" {
		return nil
	}
	return workspace.Validate(ctx, s.database, actor, scope)
}

// ListServices lists a page of the selected workspace's services (of one machine when q.MachineID is set): its
// machines' services, its all-machines names and its top-level names.
func (s *Service) ListServices(ctx context.Context, actor string, scope workspace.Scope, q ServiceQuery) (page ServicePage, resultErr error) {
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return page, e
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if e != nil {
		return page, e
	}
	defer captureServiceRollback(tx, &resultErr)
	limit := min(max(q.Limit, 1), MaxWorkspaceServices())
	rows, total, e := s.servicesTx(ctx, tx, actor, scope, "", q, limit+1)
	if e != nil {
		return page, e
	}
	page.Total = total
	if page.More = len(rows) > limit; page.More {
		rows = rows[:limit]
		page.NextKey, page.NextID = rows[limit-1].key, rows[limit-1].ID
	}
	if page.Items, e = s.markReachable(ctx, tx, actor, rows); e != nil {
		return page, e
	}
	return page, tx.Commit()
}

func (s *Service) serviceTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, id string) (wire.Service, error) {
	rows, _, e := s.servicesTx(ctx, tx, actor, scope, id, ServiceQuery{}, 1)
	if e == nil && len(rows) == 0 {
		e = ErrServiceNotFound
	}
	if e != nil {
		return wire.Service{}, e
	}
	out, e := s.markReachable(ctx, tx, actor, rows)
	if e != nil {
		return wire.Service{}, e
	}
	return out[0], nil
}

func (s *Service) servicesTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, id string, q ServiceQuery, limit int) (out []listedService, total int, resultErr error) {
	admin, e := workspaceAdmin(ctx, tx, actor, scope)
	if e != nil {
		return nil, 0, e
	}
	rows, e := tx.QueryContext(ctx, serviceSelect, actor, scope.TeamID, limit, id, q.MachineID, q.Q, q.After, q.AfterKey, max(q.Offset, 0), seconds(probeAnswerWait), s.LocalAccessBaseDomain, admin, auth.ScopedToken(ctx), q.Kind)
	if e != nil {
		return nil, 0, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var r listedService
		var wake wire.WakeState
		var woken sql.NullTime
		var on wire.ServiceOn
		var onScope string
		if e = rows.Scan(&r.ID, &r.MachineID, &r.MachineAlias, &r.Name, &r.Kind, &r.Scope, &r.Port, &r.Target, &r.Ports, &r.PortsChecking, &r.Address, &r.MAC,
			&r.CreatedBy.ID, &r.CreatedBy.DisplayName, &r.CreatedAt, &r.CanManage, &r.CanMaintain, &r.ReachableByYou, &r.HostCount, &r.AppCount, &on.ID, &on.Name, &on.Kind, &onScope, &r.key, &total,
			&wake.State, &woken, &wake.Error, &r.LastSeen, &r.PortsMore, &r.Elsewhere); e != nil {
			return nil, 0, e
		}
		if wake.State != "" {
			wake.RequestedAt = woken.Time
			r.Wake = &wake
		}
		if r.Scope != wire.ScopeMachine { // as requireServiceManagerTx
			r.CanManage = admin && (r.CanManage || r.Scope == wire.ScopeAllMachines)
		}
		r.CanMaintain = r.CanMaintain || r.CanManage
		if r.Scope == wire.ScopeAllMachines {
			r.FQDN = r.Name + ".*." + s.LocalAccessBaseDomain
		} else {
			under := []string{strings.ToLower(r.MachineAlias)}
			if on.ID != "" {
				r.On = &on
			}
			if on.Kind == wire.KindHost {
				under = wire.ServiceNames(on.Name, onScope, under)
			}
			r.Names = wire.ServiceNames(r.Name, r.Scope, under)
			r.FQDN = r.Names[0] + "." + s.LocalAccessBaseDomain
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// markReachable returns the records with reachable_by_you set for ports too (serviceSelect sets it for host and subnet
// services): a machine's port through the same per-port authority the snapshot uses. An all-machines name names no
// single machine.
func (s *Service) markReachable(ctx context.Context, tx *sql.Tx, actor string, rows []listedService) ([]wire.Service, error) {
	out := make([]wire.Service, len(rows))
	var machines []string
	var ports []int32
	for i, r := range rows {
		out[i] = r.Service
		if r.Kind == wire.KindPort && r.MachineID != "" {
			machines, ports = append(machines, r.MachineID), append(ports, int32(r.Port))
		}
	}
	granted, e := grantedPortsTx(ctx, tx, actor, machines, ports)
	if e != nil {
		return nil, e
	}
	for i, r := range out {
		if r.Kind == wire.KindPort && r.MachineID != "" {
			out[i].ReachableByYou = granted[machinePort{r.MachineID, int32(r.Port)}]
		}
	}
	return out, nil
}

// PublishService publishes a service. Machine managers publish on their machines (every kind); short names and names on every
// machine are for workspace owners and admins, a short one only on a machine they manage. Publishing the same name, kind and target again updates the port
// (kind port) or the port set; a name the machine uses for another service is refused (NameTakenError).
func (s *Service) PublishService(ctx context.Context, actor string, scope workspace.Scope, in wire.ServicePublish) (wire.Service, error) {
	in, e := wire.ValidateServicePublish(in)
	if e != nil {
		return wire.Service{}, e
	}
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return wire.Service{}, e
	}
	var out wire.Service
	err := db.RetrySerializable(ctx, func() (e error) {
		out, e = s.publishAttempt(ctx, actor, scope, in)
		return e
	})
	return out, err
}

func (s *Service) publishAttempt(ctx context.Context, actor string, scope workspace.Scope, in wire.ServicePublish) (out wire.Service, resultErr error) {
	tx, e := db.BeginSerializable(ctx, s.DB)
	if e != nil {
		return out, e
	}
	defer captureServiceRollback(tx, &resultErr)
	before, e := publishedStates(ctx, tx, actor, scope, in)
	if e != nil {
		return out, e
	}
	var id string
	if in.Scope == wire.ScopeAllMachines {
		id, e = publishAllMachinesNameTx(ctx, tx, actor, scope, in)
	} else {
		id, in.Scope, e = publishMachineServiceTx(ctx, tx, actor, scope, in)
	}
	if e != nil {
		return out, e
	}
	if e = publishPortNames(ctx, tx, actor, scope, in.Scope, in.MachineID); e != nil {
		return out, e
	}
	if out, e = s.serviceTx(ctx, tx, actor, scope, id); e != nil {
		return out, e
	}
	after, e := publishedStates(ctx, tx, actor, scope, in)
	if e != nil {
		return out, e
	}
	if after[id] != before[id] { // publishing the same thing again changes nothing
		event := "service.changed"
		if before[id] == "" {
			event = "service.published"
		}
		if e = recordService(ctx, tx, actor, scope, event, publishedName{id, in.Scope, out.MachineID, out.Name, out.Kind}); e != nil {
			return out, e
		}
	}
	return out, tx.Commit()
}

// publishScopeTx is the scope of a published service: the one asked for, else the one it already has, else for a host the
// short name when the actor may set those, and the name under the machine for everything else.
func publishScopeTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, kind, asked, now string) (string, error) {
	if asked != "" || now != "" {
		return cmp.Or(asked, now), nil
	}
	if kind != wire.KindHost {
		return wire.ScopeMachine, nil
	}
	admin, e := workspaceAdmin(ctx, tx, actor, scope)
	if e != nil || !admin {
		return wire.ScopeMachine, e
	}
	return wire.ScopeTopLevel, nil
}

// shortNameFreeTx allows the actor name as a short name of a service of machine: a workspace admin, on a machine of the
// workspace, when nothing else there has it (workspace_names). Publishing never moves a name to another machine or target.
func shortNameFreeTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, machine, name, id string) error {
	if e := requireWorkspaceAdmin(ctx, tx, actor, scope); e != nil {
		return e
	}
	if name == "gateway" {
		return wire.ErrInvalid // gateway.<domain> is the local browser gateway's own name
	}
	held := &NameTakenError{Name: name, Hidden: auth.ScopedToken(ctx).Valid}
	var ours, isMachine bool
	e := tx.QueryRowContext(ctx, `WITH ws AS (`+workspaceMachines+`) SELECT EXISTS(SELECT 1 FROM ws WHERE id=$3),
 n.machine_id IS NOT NULL OR EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b JOIN paperboat.user_machines m ON m.id=b.resource_id
  WHERE b.team_id=$2 AND b.resource_kind='machine' AND b.active AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND lower(m.alias)=$4),
 coalesce(p.kind,''),coalesce(p.target,''),coalesce(p.port,0)
FROM (SELECT 1) one LEFT JOIN paperboat.workspace_names n ON n.workspace=CASE WHEN $2='' THEN $1 ELSE 'team:'||$2 END AND n.name=$4 AND n.service_id IS DISTINCT FROM $5
 LEFT JOIN paperboat.machine_port_names p ON p.id=n.service_id`, actor, scope.TeamID, machine, name, id).Scan(&ours, &isMachine, &held.Kind, &held.Target, &held.Port)
	switch {
	case e != nil:
		return e
	case !ours:
		return ErrDenied
	case isMachine:
		held.Kind = machinealias.Machine
		return held
	case held.Kind != "":
		return held
	}
	return nil
}

// publishMachineServiceTx publishes a service of a machine and returns its ID and the scope whose viewers must be told.
func publishMachineServiceTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, in wire.ServicePublish) (id, told string, e error) {
	if e = publishServiceAllowedTx(ctx, tx, actor, scope, in.MachineID); e != nil {
		return "", "", e
	}
	var device, network string
	if in.Kind == wire.KindHostPort {
		if in.Target, device, network, e = standsOnTx(ctx, tx, actor, scope, in); e != nil {
			return "", "", e
		}
	}
	var now, standsOn string
	held := &NameTakenError{Name: in.Name}
	e = tx.QueryRowContext(ctx, `SELECT id,scope,kind,coalesce(target,''),coalesce(port,0),coalesce(ports,''),coalesce(device_id,network_id,'') FROM paperboat.machine_port_names n
 WHERE machine_id=$3 AND name=$4 AND device_id IS NOT DISTINCT FROM nullif($5,'') AND `+inWorkspace,
		actor, scope.TeamID, in.MachineID, in.Name, device).Scan(&id, &now, &held.Kind, &held.Target, &held.Port, &held.Ports, &standsOn)
	if e != nil && !machineServiceRowMissing(e) {
		return "", "", e
	}
	published := e == nil
	if published && (held.Kind != in.Kind || held.Target != in.Target || standsOn != in.On) {
		return "", "", held
	}
	if in.Scope, e = publishScopeTx(ctx, tx, actor, scope, in.Kind, in.Scope, now); e != nil {
		return "", "", e
	}
	if told = in.Scope; now == wire.ScopeTopLevel {
		told = now
	}
	if in.Scope != wire.ScopeMachine {
		e = shortNameFreeTx(ctx, tx, actor, scope, in.MachineID, in.Name, id)
	} else if now == wire.ScopeTopLevel { // giving a short name back is a workspace admin's too
		e = requireWorkspaceAdmin(ctx, tx, actor, scope)
	}
	if e != nil {
		return "", "", e
	}
	if published {
		// The same service again: a port name moves to the new port, a LAN service gains the ports and its host is
		// checked again.
		var ports string
		if ports, e = wire.AddPorts(held.Ports, string(in.Ports)); e != nil {
			return "", "", e
		}
		_, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET port=nullif($2::integer,0),ports=nullif($3,''),
 ports_check_requested_at=CASE WHEN kind='host' THEN now() END,scope=$4 WHERE id=$1`, id, in.Port, ports, in.Scope)
		if e == nil && in.Ports != "" {
			e = keepPortsTx(ctx, tx, id, string(in.Ports), "")
		}
		if e == nil && (in.Kind == wire.KindHost || in.Kind == wire.KindSubnet) {
			e = forgetNetworkTx(ctx, tx, id)
		}
		if e == nil && in.Port != held.Port { // a deny on the service follows it, also once it is unpublished
			_, e = tx.ExecContext(ctx, `UPDATE paperboat.workspace_policy_rules SET service_port=$2 WHERE target_kind='service' AND target_id=$1`, id, in.Port)
		}
	} else {
		if e = workspaceServiceLimitTx(ctx, tx, scope.TeamID, actor); e != nil {
			return "", "", e
		}
		named := string(in.Ports)
		if in.Kind == wire.KindHost {
			var hinted string
			if hinted, e = discoveredPortsTx(ctx, tx, in.MachineID, in.Target); e != nil {
				return "", "", e
			}
			in.Ports = wire.PortList(unionPorts(string(in.Ports), hinted))
		}
		e = tx.QueryRowContext(ctx, insertServiceSQL+` RETURNING id`, in.Name, in.Port, in.MachineID, actor, in.Kind, in.Target, string(in.Ports), in.Scope, scope.TeamID, device, network).Scan(&id)
		if refused := (*pgconn.PgError)(nil); errors.As(e, &refused) && refused.ConstraintName == "machine_port_names_address_check" {
			e = ErrServiceLimit // every address of the workspace is in use
		}
		if e == nil && named != "" {
			e = keepPortsTx(ctx, tx, id, named, "")
		}
	}
	if e == nil && in.Kind == wire.KindSubnet {
		e = scanSubnetTx(ctx, tx, actor, in.MachineID, id)
	}
	if e == nil && (in.Kind == wire.KindHost || in.Kind == wire.KindSubnet) {
		_, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, in.MachineID)
	}
	return id, told, e
}

// standsOnTx is the target of a host_port and the host or subnet its workspace publishes there that holds it, one of the two: a
// host's own target, or an address inside a subnet. Anything else is refused: without it the port is not open.
func standsOnTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, in wire.ServicePublish) (target, device, network string, e error) {
	var kind, published string
	e = tx.QueryRowContext(ctx, `SELECT kind,target FROM paperboat.machine_port_names n WHERE id=$3 AND machine_id=$4 AND kind IN ('host','subnet') AND `+inWorkspace, actor, scope.TeamID, in.On, in.MachineID).Scan(&kind, &published)
	if machineServiceRowMissing(e) {
		return "", "", "", ErrServiceNotFound
	}
	if e != nil {
		return "", "", "", e
	}
	if kind == wire.KindHost {
		if in.Target != "" && in.Target != published {
			return "", "", "", wire.ErrInvalid
		}
		return published, in.On, "", nil
	}
	subnet, e := netip.ParsePrefix(published)
	if e != nil {
		return "", "", "", e
	}
	if ip, e := netip.ParseAddr(in.Target); e != nil || !subnet.Contains(ip) {
		return "", "", "", ErrNotInSubnet
	}
	return in.Target, "", in.On, nil
}

// unionPorts adds detected ports (mDNS hints, the common-port check) to a canonical set; a union past the bounds
// keeps the set: detected extras are dropped, never the user's own ports.
func unionPorts(set, add string) string {
	if u, e := wire.AddPorts(set, add); e == nil {
		return u
	}
	return set
}

// discoveredPortsTx returns the mDNS service ports that discovery saw at target in the last 24 hours ("" if none).
func discoveredPortsTx(ctx context.Context, tx *sql.Tx, machine, target string) (string, error) {
	var ports string
	e := tx.QueryRowContext(ctx, `SELECT coalesce(string_agg((s->>'port')||CASE WHEN s->>'type' LIKE '%.\_udp' THEN '/udp' ELSE '' END,','),'') FROM paperboat.machine_lan_discoveries d, jsonb_array_elements(d.items) i,
 jsonb_array_elements(i->'mdns_services') s WHERE d.machine_id=$1 AND d.finished_at>now()-interval '24 hours' AND i->>'ip'=$2`, machine, target).Scan(&ports)
	return ports, e
}

// publishAllMachinesNameTx names a port on every machine of the workspace (owners and admins), or moves such a name to
// another port.
func publishAllMachinesNameTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, in wire.ServicePublish) (id string, e error) {
	if e = requireWorkspaceAdmin(ctx, tx, actor, scope); e != nil {
		return "", e
	}
	if in.MachineID != "" {
		return "", wire.ErrInvalid
	}
	if e = workspaceServiceLimitTx(ctx, tx, scope.TeamID, actor); e != nil {
		return "", e
	}
	e = tx.QueryRowContext(ctx, `INSERT INTO paperboat.machine_port_names(scope,name,port,owner_account_id,owner_team_id,created_by)
 VALUES ('all_machines',$1,$2,CASE WHEN $3='' THEN $4 END,nullif($3,''),$4)
 ON CONFLICT (scope,coalesce(owner_team_id,owner_account_id),name) WHERE scope<>'machine' DO UPDATE SET port=EXCLUDED.port RETURNING id`,
		in.Name, in.Port, scope.TeamID, actor).Scan(&id)
	return id, e
}

// workspaceServiceLimitTx refuses a new service of a workspace (team, or owner's Personal) that
// already has MaxWorkspaceServices.
func workspaceServiceLimitTx(ctx context.Context, tx *sql.Tx, team, owner string) error {
	var count int
	if e := tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.machine_port_names n LEFT JOIN paperboat.user_machines m ON m.id=n.machine_id
 WHERE (n.scope<>'machine' OR m.deleted_at IS NULL AND m.revoked_at IS NULL) AND `+inWorkspace, owner, team).Scan(&count); e != nil {
		return e
	}
	if count >= MaxWorkspaceServices() {
		return ErrServiceLimit
	}
	return nil
}

// changedService is a service of the selected workspace that a rename, unpublish or wake acts on.
type changedService struct {
	scope, machine, name, kind, target, ports, mac string
	port                                           int
	reachable                                      bool // host and subnet services: by the actor
	elsewhere                                      bool // the machine is in another network
}

func serviceForChangeTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, id string) (c changedService, e error) {
	e = tx.QueryRowContext(ctx, `WITH ws AS (`+workspaceMachines+`) SELECT n.scope,coalesce(n.machine_id,''),n.name,n.kind,coalesce(n.target,''),coalesce(n.ports,''),coalesce(n.mac::text,''),
 paperboat.viewer_reaches_service($1,n.id),coalesce(n.port,0),n.elsewhere
FROM paperboat.machine_port_names n
WHERE n.id=$3 AND `+inWorkspace+` AND (n.scope<>'machine' OR n.machine_id IN (SELECT id FROM ws))`,
		actor, scope.TeamID, id).Scan(&c.scope, &c.machine, &c.name, &c.kind, &c.target, &c.ports, &c.mac, &c.reachable, &c.port, &c.elsewhere)
	if machineServiceRowMissing(e) {
		return c, ErrServiceNotFound
	}
	return c, e
}

// requireServiceManagerTx: a service of a machine changes with machine management (renaming or unpublishing one of its own
// ports with looking after it), one with a short name also needs a workspace admin, and a name on every machine only that.
func requireServiceManagerTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, c changedService) error {
	if c.scope != wire.ScopeMachine {
		if e := requireWorkspaceAdmin(ctx, tx, actor, scope); e != nil || c.scope == wire.ScopeAllMachines {
			return e
		}
	}
	right := manages
	if c.kind == wire.KindPort {
		right = maintains
	}
	return requireRightTx(ctx, tx, actor, c.machine, right)
}

// requireRightTx: the actor has right (manages or maintains) on machine, else ErrDenied.
func requireRightTx(ctx context.Context, tx *sql.Tx, actor, machine, right string) error {
	var allowed bool
	e := tx.QueryRowContext(ctx, `SELECT `+right+`($1,$2)`, actor, machine).Scan(&allowed)
	if e == nil && !allowed {
		e = ErrDenied
	}
	return e
}

// TargetTakenError refuses moving a published host to an address another one of the machine already has.
type TargetTakenError struct{ Name, Target string }

func (e *TargetTakenError) Error() string { return "service target taken" }

// ChangeService renames a service (same rules as publishing it; the address stays), moves a host service to another
// target, and adds or removes ports of a
// host or subnet service ("22", "8000-8100" or "53/udp" each). Machine managers change machine services, workspace admins the
// workspace names.
func (s *Service) ChangeService(ctx context.Context, actor string, scope workspace.Scope, id string, in wire.ServiceChange) (wire.Service, error) {
	if (in.Name == "" && in.Target == "" && !in.SameNetwork && len(in.AddPorts) == 0 && len(in.RemovePorts) == 0) || (in.Name != "" && !wire.ValidPortName(in.Name)) ||
		len(in.AddPorts) > wire.MaxPortRanges || len(in.RemovePorts) > wire.MaxPortRanges {
		return wire.Service{}, wire.ErrInvalid
	}
	if in.Target != "" {
		var e error
		if in.Target, e = wire.CanonicalHost(in.Target); e != nil {
			return wire.Service{}, e
		}
	}
	add, remove := strings.Join(in.AddPorts, ","), strings.Join(in.RemovePorts, ",")
	for _, list := range []string{add, remove} {
		if _, e := wire.CanonicalPorts(list); e != nil {
			return wire.Service{}, e
		}
	}
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return wire.Service{}, e
	}
	var out wire.Service
	err := db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		c, e := serviceForChangeTx(ctx, tx, actor, scope, id)
		if e != nil {
			return e
		}
		if e = requireServiceManagerTx(ctx, tx, actor, scope, c); e != nil {
			return e
		}
		name, oldPorts := c.name, c.ports
		if in.Name != "" && in.Name != c.name {
			if e = renameServiceTx(ctx, tx, actor, scope, id, c, in.Name); e != nil {
				return e
			}
			name = in.Name
		}
		if in.Target != "" && in.Target != c.target {
			if c.kind != wire.KindHost {
				return wire.ErrInvalid // only a published host has an address of its own
			}
			if e = requireDenyAdminTx(ctx, tx, actor, id); e != nil {
				return e
			}
			if c.ports, e = retargetServiceTx(ctx, tx, actor, scope, id, c, in.Target); e != nil {
				return e
			}
			if e = recordService(ctx, tx, actor, scope, "service.address_changed", publishedName{id, c.scope, c.machine, name, c.kind},
				audit.Change{Field: "address", Before: c.target, After: in.Target}); e != nil {
				return e
			}
			oldPorts = c.ports // what the new address answers on is not a change of its own
		}
		if in.SameNetwork {
			if e = sameNetworkTx(ctx, tx, id, c); e != nil {
				return e
			}
		}
		if add != "" || remove != "" {
			if c.kind == wire.KindPort || c.kind == wire.KindHostPort {
				return wire.ErrInvalid // one port: publish it again to move it
			}
			ports, e := wire.AddPorts(c.ports, add)
			if e == nil {
				ports, e = wire.RemovePorts(ports, remove)
			}
			if e != nil {
				return e
			}
			if _, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET ports=nullif($2,'') WHERE id=$1`, id, ports); e != nil {
				return e
			}
			if e = keepPortsTx(ctx, tx, id, add, remove); e != nil {
				return e
			}
			c.ports = ports
		}
		if name != c.name || c.ports != oldPorts || in.SameNetwork {
			if e = recordService(ctx, tx, actor, scope, "service.changed", publishedName{id, c.scope, c.machine, name, c.kind},
				audit.Change{Field: "name", Before: c.name, After: name}, audit.Change{Field: "ports", Before: oldPorts, After: c.ports}); e != nil {
				return e
			}
		}
		if e = publishPortNames(ctx, tx, actor, scope, c.scope, c.machine); e != nil {
			return e
		}
		if out, e = s.serviceTx(ctx, tx, actor, scope, id); e != nil {
			return e
		}
		return tx.Commit()
	})
	return out, err
}

func renameServiceTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, id string, c changedService, name string) error {
	if c.scope == wire.ScopeTopLevel {
		if e := shortNameFreeTx(ctx, tx, actor, scope, c.machine, name, id); e != nil {
			return e
		}
	}
	held := &NameTakenError{Name: name}
	e := tx.QueryRowContext(ctx, `SELECT o.kind,coalesce(o.target,''),coalesce(o.port,0) FROM paperboat.machine_port_names n JOIN paperboat.machine_port_names o
 ON o.name=$2 AND o.id<>n.id AND coalesce(o.owner_team_id,o.owner_account_id)=coalesce(n.owner_team_id,n.owner_account_id)
 AND (o.machine_id=n.machine_id AND o.device_id IS NOT DISTINCT FROM n.device_id OR n.scope='all_machines' AND o.scope=n.scope) WHERE n.id=$1`, id, name).Scan(&held.Kind, &held.Target, &held.Port)
	if e == nil {
		return held
	} else if !machineServiceRowMissing(e) {
		return e
	}
	_, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET name=$2 WHERE id=$1`, id, name)
	return e
}

// retargetServiceTx moves a published host to the address a manager names, under the refusals of publishing it there.
// Its name, client address, rules and hand-added ports stay; the card is learned again at the new target and the ports
// are checked again. It returns the ports the service has now.
func retargetServiceTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, id string, c changedService, target string) (string, error) {
	if e := publishServiceAllowedTx(ctx, tx, actor, scope, c.machine); e != nil {
		return "", e
	}
	held := &TargetTakenError{Target: target}
	e := tx.QueryRowContext(ctx, `SELECT name FROM paperboat.machine_port_names n WHERE machine_id=$3 AND kind='host' AND NOT elsewhere AND target=$4 AND id<>$5 AND `+inWorkspace+` ORDER BY name LIMIT 1`,
		actor, scope.TeamID, c.machine, target, id).Scan(&held.Name)
	if e == nil {
		return "", held
	} else if !machineServiceRowMissing(e) {
		return "", e
	}
	var kept, removed string
	if e = tx.QueryRowContext(ctx, `SELECT coalesce(ports_kept,''),coalesce(ports_removed,'') FROM paperboat.machine_port_names WHERE id=$1`, id).Scan(&kept, &removed); e != nil {
		return "", e
	}
	hinted, e := discoveredPortsTx(ctx, tx, c.machine, target)
	if e != nil {
		return "", e
	}
	ports := unionPorts(kept, hinted)
	if left, e := wire.RemovePorts(ports, removed); e == nil {
		ports = left
	}
	if _, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET target=$2,ports=nullif($3,''),mac=NULL,gone_at=NULL,
 ports_missed=NULL,ports_more=false,ports_full_at=NULL,ports_full_requested_at=now(),ports_check_requested_at=now() WHERE id=$1`, id, target, ports); e != nil {
		return "", e
	}
	if e = forgetNetworkTx(ctx, tx, id); e != nil {
		return "", e
	}
	if e = moveServiceRulesTx(ctx, tx, id, target); e != nil {
		return "", e
	}
	if e = followAppsTx(ctx, tx, id, []movedDevice{{From: c.target, To: target}}); e != nil {
		return "", e
	}
	_, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, c.machine)
	return ports, e
}

// keepPortsTx remembers what a person did to a service's ports: added ones are kept when a check finds them closed,
// removed ones are not put back by a check or a connection.
func keepPortsTx(ctx context.Context, tx *sql.Tx, id, add, remove string) error {
	var kept, removed string
	e := tx.QueryRowContext(ctx, `SELECT coalesce(ports_kept,''),coalesce(ports_removed,'') FROM paperboat.machine_port_names WHERE id=$1`, id).Scan(&kept, &removed)
	if e != nil {
		return e
	}
	// A set past the bounds keeps what it was: these are only what was said about the ports.
	if added, e := wire.RemovePorts(unionPorts(kept, add), remove); e == nil {
		kept = added
	}
	if taken, e := wire.RemovePorts(unionPorts(removed, remove), add); e == nil {
		removed = taken
	}
	_, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET ports_kept=nullif($2,''),ports_removed=nullif($3,''),ports_missed=NULL WHERE id=$1`, id, kept, removed)
	return e
}

// UnpublishService removes one service of the selected workspace, under the same permission rule as publishing.
func (s *Service) UnpublishService(ctx context.Context, actor string, scope workspace.Scope, id string) error {
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return e
	}
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		c, e := serviceForChangeTx(ctx, tx, actor, scope, id)
		if e != nil {
			return e
		}
		if e = requireServiceManagerTx(ctx, tx, actor, scope, c); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM paperboat.machine_port_names WHERE id=$1`, id); e != nil {
			return e
		}
		if c.kind != wire.KindPort { // the machine stops looking for it
			if _, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, c.machine); e != nil {
				return e
			}
		}
		if e = recordService(ctx, tx, actor, scope, "service.unpublished", publishedName{id, c.scope, c.machine, c.name, c.kind}); e != nil {
			return e
		}
		if e = publishPortNames(ctx, tx, actor, scope, c.scope, c.machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// WakeService asks the publishing machine to send a Wake-on-LAN packet to a host service's MAC (from discovery).
// Whoever may reach the service, or looks after its machine, may wake it; a repeat refreshes the waiting request.
func (s *Service) WakeService(ctx context.Context, actor string, scope workspace.Scope, id string) error {
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return e
	}
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		c, e := serviceForChangeTx(ctx, tx, actor, scope, id)
		if e != nil {
			return e
		}
		if !c.reachable {
			if c.kind == wire.KindHost { // waking opens nothing
				e = requireRightTx(ctx, tx, actor, c.machine, maintains)
			} else {
				e = requireServiceManagerTx(ctx, tx, actor, scope, c)
			}
			if e != nil {
				return e
			}
		}
		if c.kind != wire.KindHost {
			return ErrNoMAC
		}
		// The packet leaves from the sharing machine: offline, it can neither wake the device nor reach it.
		var online bool
		if e = tx.QueryRowContext(ctx, `SELECT online AND state='online' FROM paperboat.user_machines WHERE id=$1`, c.machine).Scan(&online); e != nil {
			return e
		}
		if !online {
			return ErrMachineOffline
		}
		if c.elsewhere {
			return ErrElsewhere
		}
		if c.mac == "" {
			return ErrNoMAC
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO paperboat.machine_lan_wakes(service_id,machine_id,requested_by) VALUES ($1,$2,$3)
 ON CONFLICT (service_id) DO UPDATE SET requested_by=EXCLUDED.requested_by,requested_at=now(),taken=false,answered=NULL,error=''`, id, c.machine, actor); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, c.machine); e != nil {
			return e
		}
		if e = recordService(ctx, tx, actor, scope, "service.device_woken", publishedName{id, c.scope, c.machine, c.name, c.kind}); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// frontDeskTx reads the front desk the selected workspace has on a machine: port 80 over http when none is set.
func frontDeskTx(ctx context.Context, tx *sql.Tx, scope workspace.Scope, machine string) (wire.FrontDesk, error) {
	desk := wire.DefaultFrontDesk
	e := tx.QueryRowContext(ctx, `SELECT port,scheme FROM paperboat.machine_front_desks WHERE machine_id=$1 AND workspace=$2`, machine, scope.ID).Scan(&desk.Port, &desk.Scheme)
	if machineServiceRowMissing(e) {
		e = nil
	}
	return desk, e
}

// GetFrontDesk returns the selected workspace's front desk on a machine to whoever looks after the machine.
func (s *Service) GetFrontDesk(ctx context.Context, actor string, scope workspace.Scope, machine string) (desk wire.FrontDesk, resultErr error) {
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return desk, e
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if e != nil {
		return desk, e
	}
	defer captureServiceRollback(tx, &resultErr)
	if e = allowedInWorkspaceTx(ctx, tx, actor, scope, machine, maintains); e != nil {
		return desk, e
	}
	if desk, e = frontDeskTx(ctx, tx, scope, machine); e != nil {
		return desk, e
	}
	return desk, tx.Commit()
}

// SetFrontDesk sets where an unmatched <name>.<machine>.<domain> goes in the selected workspace, for whoever
// looks after the machine. It opens nothing: the port's own rules decide who reaches it.
func (s *Service) SetFrontDesk(ctx context.Context, actor string, scope workspace.Scope, machine string, desk wire.FrontDesk) error {
	if !wire.ValidFrontDesk(desk) {
		return wire.ErrInvalid
	}
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return e
	}
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		if e = allowedInWorkspaceTx(ctx, tx, actor, scope, machine, maintains); e != nil {
			return e
		}
		before, e := frontDeskTx(ctx, tx, scope, machine)
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO paperboat.machine_front_desks(machine_id,workspace,port,scheme,updated_by) VALUES ($1,$2,$3,$4,$5)
 ON CONFLICT (machine_id,workspace) DO UPDATE SET port=EXCLUDED.port,scheme=EXCLUDED.scheme,updated_by=EXCLUDED.updated_by,updated_at=now()`, machine, scope.ID, desk.Port, desk.Scheme, actor); e != nil {
			return e
		}
		if before != desk {
			if e = recordFrontDesk(ctx, tx, actor, scope, machine, before, desk); e != nil {
				return e
			}
		}
		if e = publishPortNames(ctx, tx, actor, scope, wire.ScopeMachine, machine); e != nil {
			return e
		}
		return tx.Commit()
	})
}

// workspaceAdmin: the personal workspace belongs to the actor; a team's to its owner and admins.
func workspaceAdmin(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope) (bool, error) {
	if scope.TeamID == "" {
		return true, nil
	}
	var allowed bool
	e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members member USING(team_id) WHERE t.team_id=$2 AND t.deleted_at IS NULL
 AND member.account_id=$1 AND member.active AND (t.owner_account=$1 OR member.role='admin'))`, actor, scope.TeamID).Scan(&allowed)
	return allowed, e
}

func requireWorkspaceAdmin(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope) error {
	allowed, e := workspaceAdmin(ctx, tx, actor, scope)
	if e != nil {
		return e
	}
	if !allowed {
		return ErrDenied
	}
	return nil
}

// publishPortNames moves the machine_services topic of everyone who may list the affected machines, so their
// daemons fetch the new names at once: one machine for a machine service or front desk, else the whole workspace.
func publishPortNames(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, nameScope, machine string) error {
	if nameScope == wire.ScopeMachine {
		_, e := tx.ExecContext(ctx, `SELECT paperboat.publish_machines_audience(ARRAY[$1::text],'machine_services')`, machine)
		return e
	}
	_, e := tx.ExecContext(ctx, `WITH ws AS (`+workspaceMachines+`)
SELECT paperboat.publish_machines_audience(ARRAY(SELECT id FROM ws),'machine_services')`, actor, scope.TeamID)
	return e
}

// viewerWorkspaces are the workspaces in which the viewer ($2) has the listed machines ($1): Personal for their own, and
// each of their teams the machine is in.
const viewerWorkspaces = `t AS MATERIALIZED (SELECT member.team_id FROM paperboat.team_members member JOIN paperboat.teams t ON t.team_id=member.team_id AND t.deleted_at IS NULL
  WHERE member.account_id=$2 AND member.active AND paperboat.team_paid_entitled(member.team_id) AND paperboat.team_member_sso_ok(member.team_id,$2)),
 w AS MATERIALIZED (SELECT m.id,NULL::text AS team FROM paperboat.user_machines m WHERE m.id=ANY($1::text[]) AND m.owner_team_id IS NULL AND m.user_id=$2
  UNION ALL SELECT b.resource_id,b.team_id FROM t JOIN paperboat.team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind='machine' AND b.active AND b.resource_id=ANY($1::text[]))`

// reachedIn: the viewer ($2) reaches the port in the row's own workspace. The owner of a personal machine reaches it in each.
const reachedIn = `(EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.id=%[1]s.id AND m.owner_team_id IS NULL AND m.user_id=$2)
 OR EXISTS(SELECT 1 FROM paperboat.machine_service_authorities($2,%[1]s.id,%[2]s) g WHERE g.team_id IS NOT DISTINCT FROM %[1]s.team))`

// attachPortNames adds each listed machine's port names and front desks in every workspace the viewer has it in, keeping
// only names of ports the viewer reaches in that workspace: a name grants no access. A machine name beats an all-machines
// name of the same label.
func attachPortNames(ctx context.Context, tx *sql.Tx, actor string, items []wire.Item) (resultErr error) {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, len(items))
	index := make(map[string]int, len(items))
	for i := range items {
		ids[i], index[items[i].MachineID] = items[i].MachineID, i
		items[i].PortNames, items[i].TopLevelNames, items[i].FrontDesks = []wire.PortName{}, []wire.PortName{}, []wire.WorkspaceFrontDesk{}
	}
	rows, e := tx.QueryContext(ctx, `WITH `+viewerWorkspaces+`, named(id,team,scope,name,port) AS (
SELECT w.id,w.team,n.scope,n.name,n.port FROM w JOIN paperboat.machine_port_names n ON n.machine_id=w.id AND n.kind='port' AND n.owner_team_id IS NOT DISTINCT FROM w.team
UNION ALL SELECT w.id,w.team,n.scope,n.name,n.port FROM w JOIN paperboat.machine_port_names n ON n.scope='all_machines'
 AND CASE WHEN w.team IS NULL THEN n.owner_account_id=$2 ELSE n.owner_team_id=w.team END)
SELECT id,coalesce(team,'personal'),scope,name,port FROM named WHERE `+fmt.Sprintf(reachedIn, "named", "named.port")+` ORDER BY 1,2,3 DESC,4`, ids, actor)
	if e != nil {
		return e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	named := map[[3]string]bool{} // machine, workspace, label
	for rows.Next() {
		var machine, nameScope string
		var n wire.PortName
		if e = rows.Scan(&machine, &n.Workspace, &nameScope, &n.Name, &n.Port); e != nil {
			return e
		}
		item := &items[index[machine]]
		if !slicesContainsPort(item.Services, n.Port) && !slices.ContainsFunc(item.UDPServices, func(p wire.Port) bool { return p.Port == n.Port }) {
			continue
		}
		if nameScope == wire.ScopeTopLevel {
			item.TopLevelNames = append(item.TopLevelNames, n) // and under the machine, as below
		}
		// Rows of one machine and workspace come with its own names before 'all_machines' (scope DESC), so the first label wins.
		if key := [3]string{machine, n.Workspace, n.Name}; !named[key] {
			named[key] = true
			item.PortNames = append(item.PortNames, n)
		}
	}
	if e = rows.Err(); e != nil {
		return e
	}
	// A front desk is one of the machine's ports: a viewer who reaches none in its workspace is not told of it.
	withPorts, ports := []string{}, []int32{}
	for _, item := range items {
		for _, p := range item.Services {
			withPorts, ports = append(withPorts, item.MachineID), append(ports, int32(p.Port))
		}
	}
	desks, e := tx.QueryContext(ctx, `WITH `+viewerWorkspaces+`
SELECT d.machine_id,d.workspace,d.port,d.scheme FROM w JOIN paperboat.machine_front_desks d ON d.machine_id=w.id AND d.workspace=coalesce(w.team,'personal')
 WHERE EXISTS(SELECT 1 FROM unnest($1::text[],$3::int[]) p(machine,port) WHERE p.machine=w.id AND `+fmt.Sprintf(reachedIn, "w", "p.port")+`) ORDER BY 1,2`, withPorts, actor, ports)
	if e != nil {
		return e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, desks.Close()) }()
	for desks.Next() {
		var machine string
		var desk wire.WorkspaceFrontDesk
		if e = desks.Scan(&machine, &desk.Workspace, &desk.Port, &desk.Scheme); e != nil {
			return e
		}
		item := &items[index[machine]]
		item.FrontDesks = append(item.FrontDesks, desk)
	}
	return desks.Err()
}

func slicesContainsPort(ports []wire.PublishedPort, port int) bool {
	for _, p := range ports {
		if p.Port == port {
			return true
		}
	}
	return false
}
