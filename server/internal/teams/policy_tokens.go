package teams

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// TokenScopeRowsTx checks an API token scope against the workspace's current policy (machine,
// tag, preview and tunnel names) and returns its enforcement rows for api_token_scope_rules. For a creator who may not
// read the policy, a name they cannot reach is refused as one that does not exist.
func TokenScopeRowsTx(ctx context.Context, tx *db.Tx, w Workspace, creator string, scope []policy.ScopeEntry) ([]policy.Row, policy.Errors, error) {
	cur, err := policyTx(ctx, tx, w)
	if err != nil {
		return nil, nil, err
	}
	inv, err := policyInventoryTx(ctx, tx, w)
	if err != nil {
		return nil, nil, err
	}
	c := compileStored(cur.source, inv)
	if w.TeamID != "" {
		reader, err := ReadsPolicyTx(ctx, tx, creator, w.TeamID)
		if err != nil {
			return nil, nil, err
		}
		if !reader {
			c = c.SeenBy(creator)
		}
	}
	rows, errs := c.TokenScopeRows(scope)
	return rows, errs, nil
}
