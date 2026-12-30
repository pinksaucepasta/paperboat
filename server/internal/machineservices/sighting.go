package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
			if e = reopenFormerTx(ctx, tx, machine, items); e != nil {
				return e
			}
			if seen.Complete {
				if e = dropReplacedTx(ctx, tx, machine, items); e != nil {
					return e
				}
			}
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
		if e = tx.QueryRowContext(ctx, replacedDevices+`SELECT EXISTS(SELECT 1 FROM replaced)`, machine, items).Scan(&out.Again); e != nil {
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
	 WHERE n.id=h.service_id AND n.machine_id=$1 AND NOT n.elsewhere AND h.mac IS NULL AND host(h.ip)=i->>'ip' AND coalesce(i->>'mac','')<>''`, machine, items)
	return e
}

// foundItems are the neighbours of a sighting ($2), replacedDevices the found devices of the machine ($1) that were
// already gone, whose address another card has now and whose own card answers nowhere. A device added by hand has no card.
const (
	foundItems = `WITH i AS (SELECT x->>'ip' AS ip,nullif(x->>'mac','')::macaddr AS mac,nullif(x->>'known','') AS name,x->>'label' AS label FROM jsonb_array_elements($2::jsonb) x) `

	replacedDevices = foundItems + `,replaced AS (SELECT h.service_id,h.ip FROM paperboat.machine_subnet_hosts h JOIN paperboat.machine_port_names n ON n.id=h.service_id JOIN i ON i.ip=host(h.ip)
	 WHERE n.machine_id=$1 AND NOT n.elsewhere AND h.gone_at IS NOT NULL AND i.mac<>h.mac AND NOT EXISTS(SELECT 1 FROM i o WHERE o.mac=h.mac)) `
)

// dropReplacedTx forgets the devices whose address belongs to another one now: that one gets a client address of its own.
func dropReplacedTx(ctx context.Context, tx *sql.Tx, machine string, items []byte) error {
	_, e := tx.ExecContext(ctx, replacedDevices+`DELETE FROM paperboat.machine_subnet_hosts h USING replaced r WHERE h.service_id=r.service_id AND h.ip=r.ip`, machine, items)
	return e
}

// reopenFormerTx ends what a deny keeps closed at an address its device left (1152), once another card is there.
func reopenFormerTx(ctx context.Context, tx *sql.Tx, machine string, items []byte) error {
	_, e := tx.ExecContext(ctx, foundItems+`DELETE FROM paperboat.machine_service_former_targets f USING i, paperboat.machine_port_names n
	 WHERE f.machine_id=$1 AND n.id=f.service_id AND NOT n.elsewhere AND f.target=i.ip AND i.mac<>f.mac`, machine, items)
	return e
}

type publishedHost struct{ id, workspace, target, mac string }

type publishedSubnet struct {
	id, workspace string
	prefix        netip.Prefix
}

// publishedDevicesTx are the hosts and subnets the machine publishes from the networks it is in now.
func publishedDevicesTx(ctx context.Context, tx *sql.Tx, machine string) (hosts []publishedHost, subnets []publishedSubnet, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT id,coalesce(owner_team_id,owner_account_id),kind,target,coalesce(mac::text,'') FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind IN ('host','subnet') AND NOT elsewhere ORDER BY id`, machine)
	if e != nil {
		return nil, nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var id, workspace, kind, target, mac string
		if e = rows.Scan(&id, &workspace, &kind, &target, &mac); e != nil {
			return nil, nil, e
		}
		if kind == wire.KindHost {
			hosts = append(hosts, publishedHost{id, workspace, target, mac})
		} else if prefix, e := netip.ParsePrefix(target); e == nil {
			subnets = append(subnets, publishedSubnet{id, workspace, prefix})
		}
	}
	return hosts, subnets, rows.Err()
}

// heldByAnother reports whether a host service of workspace that stays at its target publishes ip for another device than mac.
func heldByAnother(hosts []publishedHost, moving map[string]netip.Addr, workspace string, ip netip.Addr, mac string) bool {
	return slices.ContainsFunc(hosts, func(h publishedHost) bool {
		_, leaves := moving[h.id]
		return !leaves && h.workspace == workspace && h.target == ip.String() && !strings.EqualFold(h.mac, mac)
	})
}

// followHostsTx moves each published device that answers at one other address there: its name, client address, ports and
// the rules on it stay. A name target, and one whose new address another published device holds, stay. hosts have their new
// targets afterwards.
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
			if to, ok := moving[h.id]; ok && heldByAnother(hosts, moving, h.workspace, to, h.mac) {
				delete(moving, h.id)
				refused = true
			}
		}
	}
	out := []wire.Moved{}
	for i, h := range hosts {
		to, ok := moving[h.id]
		if !ok {
			continue
		}
		move := movedDevice{From: h.target, To: to.String(), MAC: h.mac}
		if _, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET target=$2,gone_at=NULL WHERE id=$1`, h.id, move.To); e != nil {
			return nil, e
		}
		if _, e := tx.ExecContext(ctx, `WITH back AS (DELETE FROM paperboat.machine_service_former_targets WHERE service_id=$1 AND target=$3)
 INSERT INTO paperboat.machine_service_former_targets(service_id,machine_id,kind,target,mac) SELECT id,machine_id,kind,$2,$4::macaddr FROM paperboat.machine_port_names WHERE id=$1
 ON CONFLICT (service_id,target) DO UPDATE SET mac=EXCLUDED.mac`, h.id, move.From, move.To, h.mac); e != nil {
			return nil, e
		}
		if e := moveServiceRulesTx(ctx, tx, h.id, move.To); e != nil {
			return nil, e
		}
		if e := followAppsTx(ctx, tx, h.id, []movedDevice{move}); e != nil {
			return nil, e
		}
		if e := recordFollowed(ctx, tx, h.id, move.From, move.To); e != nil {
			return nil, e
		}
		hosts[i].target = move.To
		out = append(out, wire.Moved{From: move.From, To: move.To})
	}
	return out, nil
}

// moveServiceRulesTx keeps a deny on a service naming it also once it is unpublished: by the address it has now.
func moveServiceRulesTx(ctx context.Context, tx *sql.Tx, id, target string) error {
	_, e := tx.ExecContext(ctx, `UPDATE paperboat.workspace_policy_rules SET service_target=$2 WHERE target_kind='service' AND target_id=$1`, id, target)
	return e
}

// movedDevice is one device that changed address, with its card when it was followed and not moved by hand.
type movedDevice struct {
	From string `json:"from"`
	To   string `json:"to"`
	MAC  string `json:"mac"`
}

// followAppsTx keeps the apps that run on a device (on: its service, or the network it is found in) at its address when
// it moves, and the denies on them, also at the address a followed device left. All moves happen at once: two devices may
// swap addresses.
func followAppsTx(ctx context.Context, tx *sql.Tx, on string, moves []movedDevice) error {
	list, e := json.Marshal(moves)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `WITH m AS (SELECT x->>'from' AS old,x->>'to' AS new,nullif(x->>'mac','')::macaddr AS mac FROM jsonb_array_elements($2::jsonb) x),
 a AS (UPDATE paperboat.machine_port_names n SET target=m.new FROM m WHERE (n.device_id=$1 OR n.network_id=$1) AND n.target=m.old RETURNING n.id,n.machine_id,n.kind,n.port,n.target,m.old,m.mac),
 back AS (DELETE FROM paperboat.machine_service_former_targets f USING a WHERE f.service_id=a.id AND f.target=a.target),
 former AS (INSERT INTO paperboat.machine_service_former_targets(service_id,machine_id,kind,target,port,mac) SELECT id,machine_id,kind,old,port,mac FROM a WHERE mac IS NOT NULL
  ON CONFLICT (service_id,target) DO UPDATE SET mac=EXCLUDED.mac)
 UPDATE paperboat.workspace_policy_rules r SET service_target=a.target FROM a WHERE r.target_kind='service' AND r.target_id=a.id`, on, list)
	return e
}

type foundHost struct {
	ip, mac string
	first   time.Time
}

// followSubnetHostsTx moves the found devices of one subnet by their MAC, inside its range, each with everything known of
// it. A move onto an address that another device's row still has waits: that row goes first (dropReplacedTx).
func followSubnetHostsTx(ctx context.Context, tx *sql.Tx, subnet publishedSubnet, hosts []publishedHost, seen []wire.Neighbor) ([]wire.Moved, error) {
	rows, e := subnetRowsTx(ctx, tx, subnet.id)
	if e != nil {
		return nil, e
	}
	moves := subnetMoves(rows, func(h foundHost) (netip.Addr, bool) {
		to, ok := wire.MovedTo(h.mac, h.ip, seen)
		return to, ok && subnet.prefix.Contains(to) && !heldByAnother(hosts, nil, subnet.workspace, to, h.mac)
	})
	if len(moves) == 0 {
		return nil, nil
	}
	list, e := json.Marshal(moves)
	if e != nil {
		return nil, e
	}
	for _, query := range []string{
		// What a moving card finds at its new address and is not leaving itself is a younger row of the same card.
		`DELETE FROM paperboat.machine_subnet_hosts h USING m WHERE h.service_id=$1 AND h.ip=m.new AND h.mac=m.mac AND NOT EXISTS(SELECT 1 FROM m o WHERE o.old=h.ip)`,
		// Over addresses no subnet can hold: two devices may swap theirs, and a row's address is unique at every moment.
		`UPDATE paperboat.machine_subnet_hosts h SET ip='::'::inet+m.n FROM m WHERE h.service_id=$1 AND h.ip=m.old`,
		`UPDATE paperboat.machine_subnet_hosts h SET ip=m.new FROM m WHERE h.service_id=$1 AND h.ip='::'::inet+m.n`,
	} {
		if _, e = tx.ExecContext(ctx, `WITH m AS (SELECT (x->>'from')::inet AS old,(x->>'to')::inet AS new,(x->>'mac')::macaddr AS mac,n FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY l(x,n)) `+query, subnet.id, list); e != nil {
			return nil, e
		}
	}
	out := make([]wire.Moved, len(moves))
	for i, m := range moves {
		out[i] = wire.Moved{From: m.From, To: m.To}
	}
	return out, followAppsTx(ctx, tx, subnet.id, moves)
}

// subnetMoves are the rows that change address now. Of two rows for one card the older one, the address people know,
// stays; a row that is not moving itself keeps its address closed to every other card.
func subnetMoves(rows []foundHost, movedTo func(foundHost) (netip.Addr, bool)) []movedDevice {
	at, moving, taken := map[string]foundHost{}, map[string]string{}, map[string]foundHost{}
	for _, h := range rows {
		at[h.ip] = h
		to, ok := movedTo(h)
		if other, twice := taken[to.String()]; !ok || twice && !h.first.Before(other.first) {
			continue
		} else if twice {
			delete(moving, other.ip)
		}
		moving[h.ip], taken[to.String()] = to.String(), h
	}
	for again := true; again; { // one that stays can hold up another
		again = false
		for from, to := range moving {
			there, held := at[to]
			if _, leaves := moving[to]; !held || leaves || there.mac == at[from].mac && there.first.After(at[from].first) {
				continue
			}
			delete(moving, from)
			again = true
		}
	}
	var out []movedDevice
	for _, h := range rows {
		if to, ok := moving[h.ip]; ok {
			out = append(out, movedDevice{From: h.ip, To: to, MAC: h.mac})
		}
	}
	return out
}

func subnetRowsTx(ctx context.Context, tx *sql.Tx, service string) (out []foundHost, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT host(ip),coalesce(mac::text,''),first_seen FROM paperboat.machine_subnet_hosts WHERE service_id=$1 ORDER BY ip`, service)
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var h foundHost
		if e = rows.Scan(&h.ip, &h.mac, &h.first); e != nil {
			return nil, e
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// presenceTx keeps the found devices' names and marks who is gone or back. It gives no row another MAC: the device it was
// may only be silent (dropReplacedTx).
// A device whose MAC was never seen (added by hand, or behind a router) is never gone, and a subnet the scan found
// nothing in is not judged.
func presenceTx(ctx context.Context, tx *sql.Tx, machine string, items []byte, seen wire.Sighting) (bool, error) {
	statements := []struct {
		query string
		run   bool
	}{
		{foundItems + `UPDATE paperboat.machine_subnet_hosts h SET name=coalesce(i.name,h.name),label=i.label,gone_at=NULL FROM i, paperboat.machine_port_names n
	 WHERE n.id=h.service_id AND n.machine_id=$1 AND NOT n.elsewhere AND host(h.ip)=i.ip AND (h.mac IS NULL OR i.mac IS NULL OR h.mac=i.mac)
	  AND (h.gone_at IS NOT NULL OR i.name<>h.name OR i.label<>h.label)`, true},
		{foundItems + `UPDATE paperboat.machine_port_names n SET gone_at=NULL FROM i
	 WHERE n.machine_id=$1 AND n.kind='host' AND NOT n.elsewhere AND n.gone_at IS NOT NULL AND n.target=i.ip AND (n.mac IS NULL OR i.mac IS NULL OR n.mac=i.mac)`, true},
		// last_seen is when it was last there, which also keeps a full subnet from dropping it before older ones.
		{foundItems + `UPDATE paperboat.machine_subnet_hosts h SET gone_at=now(),last_seen=now() FROM paperboat.machine_port_names n
	 WHERE n.id=h.service_id AND n.machine_id=$1 AND NOT n.elsewhere AND h.gone_at IS NULL AND h.mac IS NOT NULL AND EXISTS(SELECT 1 FROM i WHERE i.ip::inet<<=n.target::inet) AND NOT EXISTS(SELECT 1 FROM i WHERE i.ip=host(h.ip) AND (i.mac IS NULL OR i.mac=h.mac))`, seen.Complete},
		{foundItems + `UPDATE paperboat.machine_port_names n SET gone_at=now()
	 WHERE n.machine_id=$1 AND n.kind='host' AND NOT n.elsewhere AND n.gone_at IS NULL AND n.mac IS NOT NULL AND EXISTS(SELECT 1 FROM i) AND NOT EXISTS(SELECT 1 FROM i WHERE i.ip=n.target AND (i.mac IS NULL OR i.mac=n.mac))`, seen.Complete},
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

// watchedTx is what the machine looks for by itself (wire.LANWatch), in every network it publishes from: empty when it
// publishes no host or subnet.
func watchedTx(ctx context.Context, tx *sql.Tx, machine string) (out wire.LANWatch, err error) {
	out = wire.LANWatch{Services: []wire.WatchedService{}, Devices: []wire.WatchedDevice{}}
	var services, devices []byte
	// A host published by name has no device to follow: the name is resolved when it is dialed.
	e := tx.QueryRowContext(ctx, `WITH s AS (SELECT id,kind,target,network,elsewhere,mac FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind IN ('host','subnet')),
 d AS (SELECT 0 AS o,id,target::text AS ip,coalesce(mac::text,'') AS mac FROM s WHERE kind='host' AND target ~ '^[0-9.]+$|:'
  UNION ALL (SELECT 1,s.id,host(h.ip),h.mac::text FROM s JOIN paperboat.machine_subnet_hosts h ON h.service_id=s.id WHERE h.mac IS NOT NULL ORDER BY s.elsewhere,h.ip,s.id LIMIT $2))
 SELECT coalesce((SELECT jsonb_agg(jsonb_build_object('id',id,'target',target,'network',coalesce(network,''),'here',NOT elsewhere) ORDER BY id) FROM s),'[]'),
  coalesce((SELECT jsonb_agg(jsonb_build_object('service_id',id,'ip',ip,'mac',mac) ORDER BY o,ip,id) FROM d),'[]')`, machine, maxWatched).Scan(&services, &devices)
	if e != nil {
		return out, e
	}
	return out, errors.Join(json.Unmarshal(services, &out.Services), json.Unmarshal(devices, &out.Devices))
}
