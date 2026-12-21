-- +goose Up
-- Validates the checks 595-598 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.workspace_policy_rules VALIDATE CONSTRAINT workspace_policy_rules_target_kind_check;
ALTER TABLE paperboat.api_token_scope_rules VALIDATE CONSTRAINT api_token_scope_rules_target_kind_check;
ALTER TABLE paperboat.recipe_reach_rules VALIDATE CONSTRAINT recipe_reach_rules_target_kind_check;
ALTER TABLE paperboat.user_machine_access_sessions VALIDATE CONSTRAINT machine_access_session_purpose;

-- +goose Down
-- Forward only.
