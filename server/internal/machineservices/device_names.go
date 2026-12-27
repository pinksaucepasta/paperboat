package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// shownHostName is what a subnet's device h is called.
const shownHostName = `coalesce(nullif(h.name,''),h.label)`

// namedNeighbor is a neighbour as the queries read it: known is the name it gave itself ("" without one), label what it
// is called without.
type namedNeighbor struct {
	wire.Neighbor
	Known string `json:"known"`
	Label string `json:"label"`
}

func namedNeighbors(items []wire.Neighbor) ([]byte, error) {
	out := make([]namedNeighbor, len(items))
	for i, n := range items {
		out[i] = namedNeighbor{n, wire.KnownName(n), wire.Described(n)}
	}
	return json.Marshal(out)
}

// nameSubnetHostsTx gives a subnet's devices the names a scan found (found is namedNeighbors'), never to another device
// than the one its address is kept for.
func nameSubnetHostsTx(ctx context.Context, tx *sql.Tx, service string, found []byte) error {
	_, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_subnet_hosts h SET name=coalesce(nullif(i->>'known',''),h.name),label=i->>'label' FROM jsonb_array_elements($2::jsonb) i
	 WHERE h.service_id=$1 AND host(h.ip)=i->>'ip' AND jsonb_array_length(i->'sources')>0 AND (h.mac IS NULL OR coalesce(i->>'mac','')='' OR h.mac=(i->>'mac')::macaddr)
	  AND (h.name,h.label) IS DISTINCT FROM (coalesce(nullif(i->>'known',''),h.name),i->>'label')`, service, found)
	return e
}

// keepNamesTx gives the devices of a new scan that say no name now the one they had in the machine's scan before.
func keepNamesTx(ctx context.Context, tx *sql.Tx, machine string, items []wire.Neighbor) error {
	var raw []byte
	e := tx.QueryRowContext(ctx, `SELECT items FROM paperboat.machine_lan_discoveries WHERE machine_id=$1`, machine).Scan(&raw)
	if machineServiceRowMissing(e) {
		return nil
	} else if e != nil {
		return e
	}
	var earlier []wire.Neighbor
	if e = json.Unmarshal(raw, &earlier); e != nil {
		return e
	}
	wire.KeepNames(items, earlier)
	return nil
}
