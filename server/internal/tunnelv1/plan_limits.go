package tunnelv1

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// planActor is who the audit log and the tunnel's own log name for what the plan did.
const planActor = "paperboat-server.tunnel-limits"

// TransitionByPlan pauses or resumes a tunnel because of its workspace's plan, as a person's pause or resume does. wanted
// decides in the transaction, with the machine's writes held off: the state, or "" to leave the tunnel as it is.
func (r *SQLRepository) TransitionByPlan(ctx context.Context, tunnelID, machine string, wanted func(context.Context, *db.Tx) (string, error)) error {
	return r.inMachineTx(ctx, machine, func(ctx context.Context, tx *db.Tx) error {
		state, err := wanted(ctx, tx)
		if err != nil || state == "" {
			return err
		}
		var account string
		var generation int64
		if err := tx.QueryRow(ctx, `SELECT account_id,generation FROM tunnels WHERE id=$1`, tunnelID).Scan(&account, &generation); err != nil {
			return translate(err)
		}
		key := fmt.Sprintf("plan:%s:%s:%d", state, tunnelID, generation)
		digest := shortDigest(key)
		_, err = transitionTx(ctx, tx, StateRecord{OperationID: "op_" + digest, AuditEventID: "aud_" + digest, TunnelID: tunnelID, AccountID: account,
			DesiredState: state, ExpectedGeneration: generation, IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)),
			ActorID: planActor, ActorType: "system", CorrelationID: "plan:" + digest, ByPlan: true}, r.now().UTC())
		return err
	})
}
