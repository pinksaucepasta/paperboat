package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// maxWatched bounds the devices one machine is told to follow.
const maxWatched = 2 * wire.MaxSubnetHosts

// RecordSighting stores what a publishing machine sees on its network by itself (report validated by
// wire.ValidateDiscoveryReport): published devices seen only at another address move there (Follow), new devices of its
// subnets get an address, and those not listed by a Complete sighting are marked gone. A machine that publishes no
// host or subnet is refused (ErrNotRequested). Viewers hear of it only when something changed.
func (s *Service) RecordSighting(ctx context.Context, machine string, seen wire.Sighting) (out wire.SightingAnswer, err error) {
	items, err := namedNeighbors(seen.Items)
	if err != nil {
		return out, err
	}
	err = db.RetrySerializable(ctx, func() (resultErr error) {
		out = wire.SightingAnswer{Moved: []wire.Moved{}}
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		hosts, subnets, e := publishedDevicesTx(ctx, tx, machine)
		if e != nil {
			return e
		}
		if len(hosts)+len(subnets) == 0 {
			return ErrNotRequested
		}
		if seen.Follow {
			if out.Moved, e = followHostsTx(ctx, tx, hosts, seen.Items); e != nil {
				return e
			}
			for _, subnet := range subnets {
				moved, e := followSubnetHostsTx(ctx, tx, subnet, hosts, seen.Items)
				if e != nil {
					return e
				}
				out.Moved = append(out.Moved, moved...)
			}
		}
		changed, e := presenceTx(ctx, tx, machine, items, seen)
		if e != nil {
			return e
		}
		for _, subnet := range subnets {
			added, e := addSubnetHostsTx(ctx, tx, subnet.id, seen.Items, true)
			if e != nil {
				return e
			}
			changed = changed || added
		}
		if e = learnHostMACsTx(ctx, tx, machine, items); e != nil {
			return e
		}
		if e = learnScannedMACs(ctx, tx, machine, items); e != nil {
			return e
		}
		if changed || len(out.Moved) > 0 {
			if e = publishSubnetHostsTx(ctx, tx, machine); e != nil {
				return e
			}
		}
		return tx.Commit()
	})
	return out, err
}

// learnHostMACsTx gives the found devices that have no MAC the one a scan saw at their address.
func learnHostMACsTx(ctx context.Context, tx *sql.Tx, machine string, items []byte) error {
	_, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_subnet_hosts h SET mac=(i->>'mac')::macaddr
	 FROM jsonb_array_elements($2::jsonb) i, paperboat.machine_port_names n
	 WHERE n.id=h.service_id AND n.machine_id=$1 AND h.mac IS NULL AND host(h.ip)=i->>'ip' AND coalesce(i->>'mac','')<>''`, machine, items)
	return e
}

type publishedHost struct{ id, target, mac string }

type publishedSubnet struct {
	id     string
	prefix netip.Prefix
}

func publishedDevicesTx(ctx context.Context, tx *sql.Tx, machine string) (hosts []publishedHost, subnets []publishedSubnet, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT id,kind,target,coalesce(mac::text,'') FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind IN ('host','subnet') ORDER BY id`, machine)
	if e != nil {
		return nil, nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var id, kind, target, mac string
		if e = rows.Scan(&id, &kind, &target, &mac); e != nil {
			return nil, nil, e
		}
		if kind == wire.KindHost {
			hosts = append(hosts, publishedHost{id, target, mac})
		} else if prefix, e := netip.ParsePrefix(target); e == nil {
			subnets = append(subnets, publishedSubnet{id, prefix})
		}
	}
	return hosts, subnets, rows.Err()
}

// heldByAnother reports whether a host service that stays at its target publishes ip for another device than mac.
func heldByAnother(hosts []publishedHost, moving map[string]netip.Addr, ip netip.Addr, mac string) bool {
	return slices.ContainsFunc(hosts, func(h publishedHost) bool {
		_, leaves := moving[h.id]
		return !leaves && h.target == ip.String() && !strings.EqualFold(h.mac, mac)
	})
}

// followHostsTx moves each published device that answers at one other address there: its name, client address, ports and
// the rules on it stay. A name target, and one whose new address another published device holds, stay.
func followHostsTx(ctx context.Context, tx *sql.Tx, hosts []publishedHost, seen []wire.Neighbor) ([]wire.Moved, error) {
	moving := map[string]netip.Addr{}
	for _, h := range hosts {
		if to, ok := wire.MovedTo(h.mac, h.target, seen); ok {
			moving[h.id] = to
		}
	}
	for refused := true; refused; { // one that stays keeps its address closed to the others
		refused = false
		for _, h := range hosts {
			if to, ok := moving[h.id]; ok && heldByAnother(hosts, moving, to, h.mac) {
				delete(moving, h.id)
				refused = true
			}
		}
	}
	out := []wire.Moved{}
	for _, h := range hosts {
		to, ok := moving[h.id]
		if !ok {
			continue
		}
		if _, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET target=$2,gone_at=NULL WHERE id=$1`, h.id, to.String()); e != nil {
			return nil, e
		}
		if e := moveServiceRulesTx(ctx, tx, h.id, to.String()); e != nil {
			return nil, e
		}
		if e := followAppsTx(ctx, tx, h.id, []wire.Moved{{From: h.target, To: to.String()}}); e != nil {
			return nil, e
		}
		out = append(out, wire.Moved{From: h.target, To: to.String()})
	}
	return out, nil
}

// moveServiceRulesTx keeps a deny on a service naming it also once it is unpublished: by the address it has now.
func moveServiceRulesTx(ctx context.Context, tx *sql.Tx, id, target string) error {
	_, e := tx.ExecContext(ctx, `UPDATE paperboat.workspace_policy_rules SET service_target=$2 WHERE target_kind='service' AND target_id=$1`, id, target)
	return e
}

// followAppsTx keeps the apps that run on a device (on: its service, or the network it is found in) at its address when
// it moves, and the denies on them. All moves happen at once: two devices may swap addresses.
func followAppsTx(ctx context.Context, tx *sql.Tx, on string, moves []wire.Moved) error {
	list, e := json.Marshal(moves)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `WITH m AS (SELECT x->>'from' AS old,x->>'to' AS new FROM jsonb_array_elements($2::jsonb) x),
 a AS (UPDATE paperboat.machine_port_names n SET target=m.new FROM m WHERE (n.device_id=$1 OR n.network_id=$1) AND n.target=m.old RETURNING n.id,n.target)
 UPDATE paperboat.workspace_policy_rules r SET service_target=a.target FROM a WHERE r.target_kind='service' AND r.target_id=a.id`, on, list)
	return e
}

type foundHost struct {
	ip, mac, address, name, label string
	ports                         sql.NullString
	check, gone                   sql.NullTime
	first                         time.Time
}

// followSubnetHostsTx moves the found devices of one subnet by their MAC, inside its range. Of two rows for one card the
// older one, the address people know, stays; another device's row, which is not there any more, takes the address that
// was left, so it keeps its own client address.
func followSubnetHostsTx(ctx context.Context, tx *sql.Tx, subnet publishedSubnet, hosts []publishedHost, seen []wire.Neighbor) ([]wire.Moved, error) {
	rows, e := subnetRowsTx(ctx, tx, subnet.id)
	if e != nil {
		return nil, e
	}
	moving, taken := map[string]netip.Addr{}, map[netip.Addr]foundHost{}
	for _, h := range rows {
		to, ok := wire.MovedTo(h.mac, h.ip, seen)
		if !ok || !subnet.prefix.Contains(to) || heldByAnother(hosts, nil, to, h.mac) {
			continue
		}
		if _, twice := taken[to]; !twice {
			moving[h.ip], taken[to] = to, h
		}
	}
	keepOlder(rows, moving, taken)
	if len(moving) == 0 {
		return nil, nil
	}
	var vacated []string // left by a mover and taken by none
	for _, h := range rows {
		if _, leaves := moving[h.ip]; !leaves {
			continue
		}
		if ip, _ := netip.ParseAddr(h.ip); taken[ip].mac == "" {
			vacated = append(vacated, h.ip)
		}
	}
	var out, shifted []wire.Moved // shifted: every row that changes address, the displaced ones too
	var again []foundHost
	for _, h := range rows {
		ip, _ := netip.ParseAddr(h.ip)
		to, leaves := moving[h.ip]
		mover, displaced := taken[ip]
		if !leaves && !displaced {
			continue
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM paperboat.machine_subnet_hosts WHERE service_id=$1 AND ip=$2::inet`, subnet.id, h.ip); e != nil {
			return nil, e
		}
		switch {
		case leaves:
			out = append(out, wire.Moved{From: h.ip, To: to.String()})
			shifted = append(shifted, wire.Moved{From: h.ip, To: to.String()})
			h.ip = to.String()
		case h.mac == "" || h.mac == mover.mac || len(vacated) == 0:
			continue
		default:
			shifted = append(shifted, wire.Moved{From: h.ip, To: vacated[0]})
			h.ip, vacated = vacated[0], vacated[1:]
		}
		again = append(again, h)
	}
	for _, h := range again {
		if _, e = tx.ExecContext(ctx, `INSERT INTO paperboat.machine_subnet_hosts(service_id,ip,address,ports,name,ports_check_requested_at,mac,gone_at,first_seen,label)
	 VALUES ($1,$2::inet,$3::inet,$4,$5,$6,nullif($7,'')::macaddr,$8,$9,$10)`, subnet.id, h.ip, h.address, h.ports, h.name, h.check, h.mac, h.gone, h.first, h.label); e != nil {
			return nil, e
		}
	}
	return out, followAppsTx(ctx, tx, subnet.id, shifted)
}

// keepOlder takes back the move of a row whose new address already holds an older row of the same card.
func keepOlder(rows []foundHost, moving map[string]netip.Addr, taken map[netip.Addr]foundHost) {
	for again := true; again; {
		again = false
		for _, at := range rows {
			ip, _ := netip.ParseAddr(at.ip)
			mover, targeted := taken[ip]
			if _, leaves := moving[at.ip]; leaves || !targeted || at.mac != "" && at.mac != mover.mac || at.first.After(mover.first) {
				continue
			}
			delete(moving, mover.ip)
			delete(taken, ip)
			again = true
		}
	}
}

func subnetRowsTx(ctx context.Context, tx *sql.Tx, service string) (out []foundHost, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT host(ip),coalesce(mac::text,''),host(address),name,ports,ports_check_requested_at,gone_at,first_seen,label FROM paperboat.machine_subnet_hosts WHERE service_id=$1 ORDER BY ip`, service)
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var h foundHost
		if e = rows.Scan(&h.ip, &h.mac, &h.address, &h.name, &h.ports, &h.check, &h.gone, &h.first, &h.label); e != nil {
			return nil, e
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// presenceTx keeps the found devices' names and MACs and marks who is gone or back. Only a Follow sighting may give a
// row another MAC, and only when its own answers nowhere: else the device it was could not be followed any more.
// A device whose MAC was never seen (added by hand, or behind a router) is never gone, and a subnet the scan found
// nothing in is not judged.
func presenceTx(ctx context.Context, tx *sql.Tx, machine string, items []byte, seen wire.Sighting) (bool, error) {
	const found = `WITH i AS (SELECT x->>'ip' AS ip,nullif(x->>'mac','')::macaddr AS mac,nullif(x->>'known','') AS name,x->>'label' AS label FROM jsonb_array_elements($2::jsonb) x) `
	statements := []struct {
		query string
		run   bool
	}{
		{found + `UPDATE paperboat.machine_subnet_hosts h SET mac=i.mac,name=coalesce(i.name,''),label=i.label FROM i, paperboat.machine_port_names n
	 WHERE n.id=h.service_id AND n.machine_id=$1 AND host(h.ip)=i.ip AND i.mac IS NOT NULL AND h.mac<>i.mac AND NOT EXISTS(SELECT 1 FROM i o WHERE o.mac=h.mac)`, seen.Follow},
		{found + `UPDATE paperboat.machine_subnet_hosts h SET name=coalesce(i.name,h.name),label=i.label,gone_at=NULL FROM i, paperboat.machine_port_names n
	 WHERE n.id=h.service_id AND n.machine_id=$1 AND host(h.ip)=i.ip AND (h.mac IS NULL OR i.mac IS NULL OR h.mac=i.mac)
	  AND (h.gone_at IS NOT NULL OR i.name<>h.name OR i.label<>h.label)`, true},
		{found + `UPDATE paperboat.machine_port_names n SET gone_at=NULL FROM i
	 WHERE n.machine_id=$1 AND n.kind='host' AND n.gone_at IS NOT NULL AND n.target=i.ip AND (n.mac IS NULL OR i.mac IS NULL OR n.mac=i.mac)`, true},
		// last_seen is when it was last there, which also keeps a full subnet from dropping it before older ones.
		{found + `UPDATE paperboat.machine_subnet_hosts h SET gone_at=now(),last_seen=now() FROM paperboat.machine_port_names n
	 WHERE n.id=h.service_id AND n.machine_id=$1 AND h.gone_at IS NULL AND h.mac IS NOT NULL AND EXISTS(SELECT 1 FROM i WHERE i.ip::inet<<=n.target::inet) AND NOT EXISTS(SELECT 1 FROM i WHERE i.ip=host(h.ip) AND (i.mac IS NULL OR i.mac=h.mac))`, seen.Complete},
		{found + `UPDATE paperboat.machine_port_names n SET gone_at=now()
	 WHERE n.machine_id=$1 AND n.kind='host' AND n.gone_at IS NULL AND n.mac IS NOT NULL AND EXISTS(SELECT 1 FROM i) AND NOT EXISTS(SELECT 1 FROM i WHERE i.ip=n.target AND (i.mac IS NULL OR i.mac=n.mac))`, seen.Complete},
	}
	changed := false
	for _, statement := range statements {
		if !statement.run {
			continue
		}
		result, e := tx.ExecContext(ctx, statement.query, machine, items)
		if e != nil {
			return false, e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return false, e
		}
		changed = changed || n > 0
	}
	return changed, nil
}

// watchedTx is what the machine looks for by itself (wire.LANWatch): empty when it publishes no host or subnet.
func watchedTx(ctx context.Context, tx *sql.Tx, machine string) (out wire.LANWatch, resultErr error) {
	out = wire.LANWatch{Subnets: []string{}, Devices: []wire.WatchedDevice{}}
	hosts, subnets, e := publishedDevicesTx(ctx, tx, machine)
	if e != nil {
		return out, e
	}
	for _, subnet := range subnets {
		out.Subnets = append(out.Subnets, subnet.prefix.String())
	}
	for _, h := range hosts {
		if _, e := netip.ParseAddr(h.target); e == nil { // a name is resolved when it is dialed: nothing to follow
			out.Devices = append(out.Devices, wire.WatchedDevice{IP: h.target, MAC: h.mac})
		}
	}
	rows, e := tx.QueryContext(ctx, `SELECT host(h.ip),h.mac::text FROM paperboat.machine_subnet_hosts h JOIN paperboat.machine_port_names n ON n.id=h.service_id
	 WHERE n.machine_id=$1 AND h.mac IS NOT NULL ORDER BY h.ip LIMIT $2`, machine, maxWatched)
	if e != nil {
		return out, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var d wire.WatchedDevice
		if e = rows.Scan(&d.IP, &d.MAC); e != nil {
			return out, e
		}
		out.Devices = append(out.Devices, d)
	}
	return out, rows.Err()
}
