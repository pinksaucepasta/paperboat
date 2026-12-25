-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_join_tokens VALIDATE CONSTRAINT selfhost_join_tokens_scope_kind_check;
ALTER TABLE paperboat.selfhost_join_tokens VALIDATE CONSTRAINT selfhost_join_tokens_maker;
ALTER TABLE paperboat.selfhost_join_tokens VALIDATE CONSTRAINT selfhost_join_tokens_operator;

-- +goose Down
SELECT 1;
