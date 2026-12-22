-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- Every access check first asks whether a deny rule closes the action (machine_policy_denies), for each machine and action
-- of a list. Few policies have one, but the question read all of the action's rules: 90 % of the time of listing a
-- 1,000-machine team with 3,000 rules.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.workspace_policy_rules_deny;
CREATE INDEX CONCURRENTLY workspace_policy_rules_deny ON paperboat.workspace_policy_rules (policy_id, action) WHERE deny;

-- +goose Down
-- Forward only.
