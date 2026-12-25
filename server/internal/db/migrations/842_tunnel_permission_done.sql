-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_favorites VALIDATE CONSTRAINT user_favorites_kind_check;
DROP FUNCTION paperboat.policy_entries_840(jsonb);
DROP FUNCTION paperboat.policy_targets_840(jsonb);
DROP FUNCTION paperboat.policy_target_840(text);
DROP FUNCTION paperboat.policy_actions_840(jsonb, boolean);
DROP FUNCTION paperboat.policy_json_840(text);

-- +goose Down
-- Forward only.
SELECT 1;
