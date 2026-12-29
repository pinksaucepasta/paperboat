package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// ErrNotInSubnet refuses a host outside the published range (or a service that is no subnet).
var ErrNotInSubnet = errors.New("address is not in this published subnet")

type subnetHostRow struct {
	IP    string `json:"ip"`
	Ports string `json:"ports"`
}

// addSubnetHostsTx gives the neighbours inside a published subnet a client address (add_subnet_hosts), with the ports
// mDNS told and the name a scan found. Only a scan (evict) may replace hosts of a full subnet: someone who may use one must not be able to
// push out the others. It reports whether any is new.
func addSubnetHostsTx(ctx context.Context, tx *sql.Tx, service string, found []wire.Neighbor, evict bool) (bool, error) {
	hosts := []subnetHostRow{}
	for _, n := range found {
		ip, e := netip.ParseAddr(n.IP)
		if e != nil {
			return false, e
		}
		if _, refused := lanaddr.Blocked(ip); refused {
			continue
		}
		row := subnetHostRow{IP: ip.Unmap().String()}
		for _, s := range n.MDNSServices {
			row.Ports = unionPorts(row.Ports, mdnsPort(s))
		}
		hosts = append(hosts, row)
	}
	if len(hosts) == 0 {
		return false, nil
	}
	encoded, e := json.Marshal(hosts)
	if e != nil {
		return false, e
	}
	var added int
	e = tx.QueryRowContext(ctx, `SELECT paperboat.add_subnet_hosts($1,$2::jsonb,$3,$4)`, service, encoded, wire.MaxSubnetHosts, evict).Scan(&added)
	if e != nil {
		return false, e
	}
	named, e := namedNeighbors(found)
	if e != nil {
		return false, e
	}
	return added > 0, nameSubnetHostsTx(ctx, tx, service, named)
}

// mdnsPort is the port of an mDNS service in a port set.
func mdnsPort(s wire.MDNSService) string {
	if strings.HasSuffix(s.Type, "._udp") {
		return wire.UDPPorts([]int{s.Port})
	}
	return strconv.Itoa(s.Port)
}

// publishSubnetHostsTx asks the machine to check the new hosts' ports and tells every daemon that lists the machine.
func publishSubnetHostsTx(ctx context.Context, tx *sql.Tx, machine string) error {
	if _, e := tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, machine); e != nil {
		return e
	}
	return publishPortNames(ctx, tx, "", workspace.Scope{}, wire.ScopeMachine, machine)
}

// UseSubnetHostTx gives a subnet's host an address the first time someone allowed to reach it opens a stream to it
// (nativeprivateaccess). A known host costs one read, and one write an hour that keeps a host in use from being replaced.
func UseSubnetHostTx(ctx context.Context, tx *sql.Tx, machine, service string, ip netip.Addr, protocol string, port int) error {
	var known, stale bool
	if e := tx.QueryRowContext(ctx, `SELECT h.ip IS NOT NULL OR EXISTS(SELECT 1 FROM paperboat.machine_port_names p JOIN paperboat.machine_port_names s ON s.id=$1 WHERE p.machine_id=$3 AND coalesce(p.owner_team_id,p.owner_account_id)=coalesce(s.owner_team_id,s.owner_account_id) AND p.kind='host' AND p.target=$2::text AND coalesce(p.network=s.network,true)),
 coalesce(h.last_seen<now()-interval '1 hour',false) FROM (SELECT 1) one LEFT JOIN paperboat.machine_subnet_hosts h ON h.service_id=$1 AND h.ip=$2::text::inet`, service, ip.String(), machine).Scan(&known, &stale); e != nil {
		return e
	}
	if stale {
		_, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_subnet_hosts SET last_seen=now() WHERE service_id=$1 AND ip=$2::inet`, service, ip.String())
		return e
	}
	if known {
		return nil
	}
	added, e := addSubnetHostsTx(ctx, tx, service, []wire.Neighbor{{IP: ip.String(), MDNSServices: []wire.MDNSService{{Type: "_used._" + protocol, Port: port}}}}, false)
	if e != nil || !added {
		return e
	}
	return publishSubnetHostsTx(ctx, tx, machine)
}

func subnetServicesTx(ctx context.Context, tx *sql.Tx, machine string) (ids []string, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT id FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='subnet' AND NOT elsewhere ORDER BY id`, machine)
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			return nil, e
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// scanSubnetTx fills a just published subnet: with the hosts of the last scan, and by asking the machine for a new one
// (unless one is running or just ran), so its hosts are usable without another step.
func scanSubnetTx(ctx context.Context, tx *sql.Tx, actor, machine, service string) error {
	var items []byte
	e := tx.QueryRowContext(ctx, `SELECT items FROM paperboat.machine_lan_discoveries WHERE machine_id=$1 AND finished_at>now()-$2::integer*interval '1 second'`, machine, seconds(discoveryLifetime)).Scan(&items)
	if e == nil {
		var found []wire.Neighbor
		if e = json.Unmarshal(items, &found); e != nil {
			return e
		}
		if _, e = addSubnetHostsTx(ctx, tx, service, found, true); e != nil {
			return e
		}
	} else if !machineServiceRowMissing(e) {
		return e
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO paperboat.machine_lan_discoveries(machine_id,requested_at,requested_by,warm,state) VALUES ($1,now(),$2,true,'pending')
 ON CONFLICT (machine_id) DO UPDATE SET requested_at=now(),requested_by=EXCLUDED.requested_by,warm=true,state='pending',error=''
 WHERE machine_lan_discoveries.requested_at<now()-$3::integer*interval '1 second'`, machine, actor, seconds(DiscoveryInterval))
	return e
}

// SubnetHostPage is one page of SubnetHosts.
type SubnetHostPage struct {
	Items []wire.SubnetHost
	Total int
}

const subnetHostSelect = `SELECT host(h.ip),host(h.address),coalesce(h.ports,''),` + shownHostName + `,coalesce(h.ports_check_requested_at>now()-$2::integer*interval '1 second',false),h.gone_at,h.ports_more,count(*) OVER ()
 FROM paperboat.machine_subnet_hosts h WHERE h.service_id=$1`

// SubnetHosts lists the devices of a subnet service (subnet_devices), matching q in the address or name, to whom may
// reach the service or manages its machine: the ones the last complete scan missed stand after the others. Who manages
// neither the machine nor the workspace is shown those they may reach, a scoped API token those its scope covers.
func (s *Service) SubnetHosts(ctx context.Context, actor string, scope workspace.Scope, id, q string, limit, offset int) (page SubnetHostPage, resultErr error) {
	page.Items = []wire.SubnetHost{}
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return page, e
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if e != nil {
		return page, e
	}
	defer captureServiceRollback(tx, &resultErr)
	_, e = subnetForUseTx(ctx, tx, actor, scope, id)
	if e != nil {
		return page, e
	}
	admin, e := workspaceAdmin(ctx, tx, actor, scope)
	if e != nil {
		return page, e
	}
	rows, e := tx.QueryContext(ctx, `SELECT host(d.ip),host(d.address),d.ports,d.name,coalesce(d.checked_at>now()-$2::integer*interval '1 second',false),
 d.last_seen,d.service_id,d.ports_more,count(*) OVER () FROM paperboat.subnet_devices($1,$6,$7,$8,$9) d
 WHERE $3='' OR strpos(lower(host(d.ip)||' '||host(d.address)||' '||d.name),lower($3))>0 ORDER BY d.last_seen IS NOT NULL,d.ip,d.service_id LIMIT $4 OFFSET $5`,
		id, seconds(subnetProbeWait), strings.TrimSpace(q), limit, offset, actor, scope.TeamID != "", admin, auth.ScopedToken(ctx))
	if e != nil {
		return page, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var h wire.SubnetHost
		if e = rows.Scan(&h.IP, &h.Address, &h.Ports, &h.Name, &h.PortsChecking, &h.LastSeen, &h.ServiceID, &h.PortsMore, &page.Total); e != nil {
			return page, e
		}
		page.Items = append(page.Items, h)
	}
	return page, rows.Err()
}

// AddSubnetHost gives one host of a subnet service an address, for whom may reach that host or manages its machine:
// for a host a scan does not see. A known host is returned as it is.
func (s *Service) AddSubnetHost(ctx context.Context, actor string, scope workspace.Scope, id, ip string) (out wire.SubnetHost, err error) {
	host, e := netip.ParseAddr(ip)
	if e != nil || host.Zone() != "" {
		return out, wire.ErrInvalid
	}
	host = host.Unmap()
	if _, refused := lanaddr.Blocked(host); refused {
		return out, wire.ErrTargetRefused
	}
	if e = s.validateWorkspace(ctx, actor, scope); e != nil {
		return out, e
	}
	err = db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		c, e := subnetForUseTx(ctx, tx, actor, scope, id)
		if e != nil {
			return e
		}
		if prefix, e := netip.ParsePrefix(c.target); e != nil || !prefix.Contains(host) {
			return ErrNotInSubnet
		}
		if e = requireSubnetAddressTx(ctx, tx, actor, c.machine, id, host.String()); e != nil {
			return e
		}
		added, e := addSubnetHostsTx(ctx, tx, id, []wire.Neighbor{{IP: host.String()}}, false)
		if e != nil {
			return e
		}
		if added {
			if e = publishSubnetHostsTx(ctx, tx, c.machine); e != nil {
				return e
			}
		}
		var total int
		e = tx.QueryRowContext(ctx, subnetHostSelect+` AND h.ip=$3::inet`, id, seconds(subnetProbeWait), host.String()).Scan(&out.IP, &out.Address, &out.Ports, &out.Name, &out.PortsChecking, &out.LastSeen, &out.PortsMore, &total)
		if machineServiceRowMissing(e) { // already a host service there, or no address is free
			return hostServiceAtTx(ctx, tx, actor, c.machine, id, host.String(), &out)
		} else if e != nil {
			return e
		}
		if added {
			if e = recordService(ctx, tx, actor, scope, "service.host_added", publishedName{id, c.scope, c.machine, c.name, c.kind}); e != nil {
				return e
			}
		}
		return tx.Commit()
	})
	return out, err
}

// hostServiceAtTx fills out with the workspace's own host service at ip, which its subnet leaves to it: the one actor may
// reach or manage, as a right to the subnet says nothing about a service published beside it (else ErrDenied).
func hostServiceAtTx(ctx context.Context, tx *sql.Tx, actor, machine, subnet, ip string, out *wire.SubnetHost) error {
	var allowed bool
	var found wire.SubnetHost
	e := tx.QueryRowContext(ctx, `SELECT target,host(address),coalesce(ports,''),name,a.allowed FROM paperboat.machine_port_names n
 CROSS JOIN LATERAL (SELECT (paperboat.viewer_reaches_service($3,n.id) OR paperboat.machine_management_allowed($3,n.machine_id))
  AND ($4::text IS NULL OR paperboat.api_token_scope_sees_item($4,'service',n.id)) AS allowed) a
 WHERE machine_id=$1 AND kind='host' AND target=$2 AND EXISTS(SELECT 1 FROM paperboat.machine_port_names s WHERE s.id=$5 AND coalesce(n.network=s.network,true)
  AND coalesce(n.owner_team_id,n.owner_account_id)=coalesce(s.owner_team_id,s.owner_account_id)) ORDER BY a.allowed DESC,id LIMIT 1`, machine, ip, actor, auth.ScopedToken(ctx), subnet).
		Scan(&found.IP, &found.Address, &found.Ports, &found.Name, &allowed)
	switch {
	case machineServiceRowMissing(e):
		return ErrServiceLimit
	case e == nil && !allowed:
		return ErrDenied
	case e == nil:
		*out = found
	}
	return e
}

// requireSubnetAddressTx: a found device is used by who may reach that IP of the subnet or manages its machine, and with a
// scoped API token only when its scope covers the IP. Else ErrDenied, whether or not there is a device.
func requireSubnetAddressTx(ctx context.Context, tx *sql.Tx, actor, machine, service, ip string) error {
	var allowed bool
	if e := tx.QueryRowContext(ctx, `SELECT (paperboat.machine_management_allowed($1,$2) OR paperboat.viewer_reaches_service($1,$3,$4))
 AND ($5::text IS NULL OR paperboat.api_token_scope_allows_service($5,$3,NULL,$4))`, actor, machine, service, ip, auth.ScopedToken(ctx)).Scan(&allowed); e != nil {
		return e
	}
	if !allowed {
		return ErrDenied
	}
	return nil
}

// subnetForUseTx is a subnet service of the selected workspace the actor may reach or manage.
func subnetForUseTx(ctx context.Context, tx *sql.Tx, actor string, scope workspace.Scope, id string) (changedService, error) {
	c, e := serviceForChangeTx(ctx, tx, actor, scope, id)
	if e != nil {
		return c, e
	}
	if c.kind != wire.KindSubnet {
		return c, ErrNotInSubnet
	}
	if !c.reachable {
		return c, requireServiceManagerTx(ctx, tx, actor, scope, c)
	}
	return c, nil
}
