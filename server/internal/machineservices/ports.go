package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// portMisses full checks in a row find a port closed before it leaves the list: a program that restarts, or one lost
// answer, does not take it away.
const portMisses = 3

// How often a device's every port is checked by itself, and how soon an opened device is checked again.
const (
	publishedCheckEvery = 24 * time.Hour
	foundCheckEvery     = 7 * 24 * time.Hour
	openedCheckEvery    = time.Minute // opening it sooner shows what that check found
)

// portSet is what is known of one device's ports (machine_port_names and machine_subnet_hosts).
type portSet struct {
	ports, kept, removed sql.NullString
	missed               []byte
	more                 bool
}

// found takes in the ports a check found open. A full check also counts the listed ones it did not find, unless a
// person added them. What a person removed stays removed.
func (p *portSet) found(tcp, udp []int, full, more bool) error {
	missed := map[string]int{}
	if len(p.missed) > 0 {
		if e := json.Unmarshal(p.missed, &missed); e != nil {
			return e
		}
	}
	open := map[int]bool{}
	for _, port := range tcp {
		open[port] = true
		delete(missed, strconv.Itoa(port))
	}
	var gone []byte
	if full {
		p.more = more
		for _, port := range wire.FirstTCPPorts(p.ports.String, wire.MaxServicePorts) {
			if open[port] || wire.HasPort(p.kept.String, port) {
				continue
			}
			key := strconv.Itoa(port)
			if missed[key]++; missed[key] >= portMisses {
				delete(missed, key)
				gone = append(append(gone, ','), key...)
			}
		}
	}
	ports := p.ports.String
	var e error
	if len(gone) > 0 {
		if ports, e = wire.RemovePorts(ports, string(gone[1:])); e != nil {
			return e
		}
	}
	// One at a time, in the order the machine reports them (web and well-known first): a full list keeps those.
	for _, port := range tcp {
		ports = unionPorts(ports, strconv.Itoa(port))
	}
	ports = unionPorts(ports, wire.UDPPorts(udp))
	if ports, e = wire.RemovePorts(ports, p.removed.String); e != nil {
		return e
	}
	p.ports = sql.NullString{String: ports, Valid: ports != ""}
	p.missed = nil
	if len(missed) > 0 {
		p.missed, e = json.Marshal(missed)
	}
	return e
}

// recordProbeTx stores one check of a host service's or a subnet device's ports. changed: what is listed differs.
func recordProbeTx(ctx context.Context, tx *sql.Tx, machine string, p wire.ProbeReport) (changed bool, err error) {
	var set portSet
	var subnet bool
	// A common-port check answers the request it names; a check of every port is taken for any published device.
	e := tx.QueryRowContext(ctx, `SELECT n.ports,n.ports_kept,n.ports_removed,n.ports_missed,n.ports_more,false FROM paperboat.machine_port_names n
	 WHERE n.id=$1 AND n.machine_id=$2 AND n.kind='host' AND n.target=$4 AND ($5 OR n.ports_check_requested_at=$3)
	 UNION ALL SELECT h.ports,NULL,NULL,h.ports_missed,h.ports_more,true FROM paperboat.machine_subnet_hosts h JOIN paperboat.machine_port_names n ON n.id=h.service_id
	 WHERE n.id=$1 AND n.machine_id=$2 AND n.kind='subnet' AND host(h.ip)=$4 AND ($5 OR h.ports_check_requested_at=$3)`,
		p.ServiceID, machine, p.RequestedAt, p.Target, p.Full).Scan(&set.ports, &set.kept, &set.removed, &set.missed, &set.more, &subnet)
	if machineServiceRowMissing(e) {
		return false, ErrNotRequested
	} else if e != nil {
		return false, e
	}
	before := set
	if p.Error == "" {
		if e = set.found(p.OpenPorts, p.OpenUDPPorts, p.Full, p.More); e != nil {
			return false, e
		}
	}
	// A check that failed still ends: the next one comes in its turn, not at once.
	done := `ports_check_requested_at=NULL`
	if p.Full {
		done = `ports_full_at=now(),ports_full_requested_at=NULL`
	}
	if subnet {
		_, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_subnet_hosts SET ports=$3,ports_missed=$4,ports_more=$5,`+done+` WHERE service_id=$1 AND ip=$2::inet`,
			p.ServiceID, p.Target, set.ports, set.missed, set.more)
	} else {
		_, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET ports=$2,ports_missed=$3,ports_more=$4,mac=coalesce(mac,nullif($5,'')::macaddr),`+done+` WHERE id=$1`,
			p.ServiceID, set.ports, set.missed, set.more, p.MAC)
	}
	return set.ports != before.ports || set.more != before.more, e
}

// RecordUsed adds a port the machine just connected to on a published device or a found one, unless a person removed it.
func (s *Service) RecordUsed(ctx context.Context, machine string, used wire.UsedPort) error {
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		rows, e := usedDeviceRowsTx(ctx, tx, machine, used.Target)
		if e != nil {
			return e
		}
		changed := false
		for _, row := range rows {
			if wire.HasPort(row.ports, used.Port) || wire.HasPort(row.removed, used.Port) {
				continue
			}
			ports := unionPorts(row.ports, strconv.Itoa(used.Port))
			if ports == row.ports { // the list is full
				continue
			}
			query := `UPDATE paperboat.machine_port_names SET ports=$2,ports_missed=ports_missed-$3::text WHERE id=$1 AND $4<>''`
			if row.found {
				query = `UPDATE paperboat.machine_subnet_hosts SET ports=$2,ports_missed=ports_missed-$3::text WHERE service_id=$1 AND host(ip)=$4`
			}
			if _, e = tx.ExecContext(ctx, query, row.id, ports, strconv.Itoa(used.Port), used.Target); e != nil {
				return e
			}
			changed = true
		}
		if changed {
			if e = publishPortNames(ctx, tx, "", workspace.Scope{}, wire.ScopeMachine, machine); e != nil {
				return e
			}
		}
		return tx.Commit()
	})
}

type usedDevice struct {
	id, ports, removed string
	found              bool
}

// usedDeviceRowsTx is the published host services at target and the found device of a subnet there.
func usedDeviceRowsTx(ctx context.Context, tx *sql.Tx, machine, target string) (out []usedDevice, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT id,coalesce(ports,''),coalesce(ports_removed,''),false FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='host' AND NOT elsewhere AND target=$2
	 UNION ALL SELECT n.id,coalesce(h.ports,''),'',true FROM paperboat.machine_subnet_hosts h JOIN paperboat.machine_port_names n ON n.id=h.service_id WHERE n.machine_id=$1 AND NOT n.elsewhere AND host(h.ip)=$2`,
		machine, target)
	if e != nil {
		return nil, e
	}
	defer func() { resultErr = withServiceCleanupFailure(resultErr, rows.Close()) }()
	for rows.Next() {
		var d usedDevice
		if e = rows.Scan(&d.id, &d.ports, &d.removed, &d.found); e != nil {
			return nil, e
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// nextCheckTx is the one device whose every port the machine checks next: one somebody opened, then one never checked,
// then the one checked longest ago. A device that is gone waits. Urgent: somebody waits for it (opened, or a device
// just published), so the machine goes fast.
func nextCheckTx(ctx context.Context, tx *sql.Tx, machine string) (*wire.ProbeRequest, error) {
	out := wire.ProbeRequest{Full: true}
	e := tx.QueryRowContext(ctx, `SELECT id,target,coalesce(asked,now()),asked IS NOT NULL OR o=0 AND checked IS NULL FROM (
	 SELECT 0 AS o,id,target,ports_full_requested_at AS asked,ports_full_at AS checked,$2::integer AS every FROM paperboat.machine_port_names
	  WHERE machine_id=$1 AND kind='host' AND NOT elsewhere AND gone_at IS NULL
	 UNION ALL SELECT 1,n.id,host(h.ip),h.ports_full_requested_at,h.ports_full_at,$3::integer FROM paperboat.machine_subnet_hosts h
	  JOIN paperboat.machine_port_names n ON n.id=h.service_id WHERE n.machine_id=$1 AND NOT n.elsewhere AND h.gone_at IS NULL) d
	 WHERE asked IS NOT NULL OR checked IS NULL OR checked<now()-every*interval '1 second'
	 ORDER BY asked DESC NULLS LAST,checked NULLS FIRST,o,id,target LIMIT 1`,
		machine, seconds(publishedCheckEvery), seconds(foundCheckEvery)).Scan(&out.ServiceID, &out.Target, &out.RequestedAt, &out.Urgent)
	if machineServiceRowMissing(e) {
		return nil, nil
	} else if e != nil {
		return nil, e
	}
	return &out, nil
}

// MaxWaitingChecks bounds the devices of one machine asked for and not yet checked, the one being checked among them
// (a machine checks one device at a time).
const MaxWaitingChecks = 16

// ErrCheckQueueFull refuses one more device while that many wait.
var ErrCheckQueueFull = errors.New("the machine's port check queue is full")

// RequestPortCheck puts a device somebody opened first in its machine's queue, unless it waits there already, was checked
// less than a minute ago or is gone: a host service, or with ip the found device of a subnet. For whom may reach the service or manages its machine.
func (s *Service) RequestPortCheck(ctx context.Context, actor string, scope workspace.Scope, id, ip string) error {
	if e := s.validateWorkspace(ctx, actor, scope); e != nil {
		return e
	}
	if ip != "" {
		addr, e := netip.ParseAddr(ip)
		if e != nil || addr.Zone() != "" {
			return wire.ErrInvalid
		}
		ip = addr.Unmap().String()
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
			if e = requireServiceManagerTx(ctx, tx, actor, scope, c); e != nil {
				return e
			}
		}
		if c.kind == wire.KindSubnet && ip != "" {
			if e = requireSubnetAddressTx(ctx, tx, actor, c.machine, id, ip); e != nil {
				return e
			}
		}
		const due = `ports_full_requested_at=now() WHERE ports_full_requested_at IS NULL AND gone_at IS NULL AND (ports_full_at IS NULL OR ports_full_at<now()-$2::integer*interval '1 second')`
		var result sql.Result
		switch {
		case c.kind == wire.KindHost && ip == "":
			result, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET `+due+` AND id=$1`, id, seconds(openedCheckEvery))
		case c.kind == wire.KindSubnet && ip != "":
			result, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_subnet_hosts SET `+due+` AND service_id=$1 AND host(ip)=$3`, id, seconds(openedCheckEvery), ip)
		default:
			return wire.ErrInvalid
		}
		if e != nil {
			return e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if n == 0 && c.kind == wire.KindSubnet {
			var known bool
			if e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.machine_subnet_hosts WHERE service_id=$1 AND host(ip)=$2)`, id, ip).Scan(&known); e != nil {
				return e
			} else if !known {
				return ErrServiceNotFound
			}
		}
		if n > 0 {
			var waiting int
			if e = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.machine_port_names
			  WHERE machine_id=$1 AND kind='host' AND gone_at IS NULL AND ports_full_requested_at IS NOT NULL)
			 +(SELECT count(*) FROM paperboat.machine_subnet_hosts h JOIN paperboat.machine_port_names n ON n.id=h.service_id
			  WHERE n.machine_id=$1 AND h.gone_at IS NULL AND h.ports_full_requested_at IS NOT NULL)`, c.machine).Scan(&waiting); e != nil {
				return e
			} else if waiting > MaxWaitingChecks {
				return ErrCheckQueueFull // rolled back: this one does not join
			}
			if _, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, c.machine); e != nil {
				return e
			}
		}
		return tx.Commit()
	})
}
