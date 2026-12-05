-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- expire_team_paid_entitlements() runs every second on the leader and read every billing workspace to find the few paid team ones past period_end.
-- Same predicate and order as its CTE, so the next due row is the first index entry.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.billing_workspaces_team_expiry;
CREATE INDEX CONCURRENTLY IF NOT EXISTS billing_workspaces_team_expiry
  ON paperboat.billing_workspaces (period_end, id)
  WHERE team_id IS NOT NULL AND state IN ('active', 'trialing');

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.billing_workspaces_team_expiry;
