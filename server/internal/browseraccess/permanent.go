package browseraccess

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

type movedSession struct {
	route            string
	policyGeneration int64
}

// movedToTunnel says how a sign-in for a preview reads on the tunnel that preview was made permanent as (migration 660),
// or nil when it is not one. The tunnel took over the preview's people, team shares and their generations, so the caller
// goes on to compare the sign-in with the tunnel's current rules as if it had been made there: at the tunnel's first
// access generation (1), so a change of who can open it ends the sign-in like any other. A sign-in from before the
// preview's last policy change is not carried over; policyGeneration 0 (a machine credential) carries none.
func movedToTunnel(ctx context.Context, tx *db.Tx, storedKind, storedID, storedRoute string, policyGeneration int64, kind, id string) (*movedSession, error) {
	if storedKind != "preview" || kind != "tunnel" {
		return nil, nil
	}
	var moved movedSession
	err := tx.QueryRow(ctx, `SELECT r.id,h.tunnel_policy_generation FROM preview_handovers h JOIN tunnel_routes r ON r.tunnel_id=h.tunnel_id AND r.name='default'
WHERE h.preview_id=$1 AND h.tunnel_id=$2 AND $1=$3 AND ($4::bigint=0 OR h.policy_generation=$4)`, storedID, id, storedRoute, policyGeneration).Scan(&moved.route, &moved.policyGeneration)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &moved, err
}
