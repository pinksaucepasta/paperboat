-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.selfhost_join_tokens_operator;
CREATE INDEX CONCURRENTLY selfhost_join_tokens_operator ON paperboat.selfhost_join_tokens (operator_id) WHERE operator_id IS NOT NULL;
RESET lock_timeout;

-- +goose Down
DROP INDEX CONCURRENTLY paperboat.selfhost_join_tokens_operator;
