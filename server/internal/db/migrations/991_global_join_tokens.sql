-- +goose Up
-- An admin makes the install line of a node for everyone: an operator, not a user. ports is what the last try saw from outside when
-- closed ports kept the node out, by "tcp/443": open or closed.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_join_tokens DROP CONSTRAINT selfhost_join_tokens_scope_kind_check,
    ALTER COLUMN created_by DROP NOT NULL,
    ADD COLUMN operator_id text,
    ADD COLUMN ports jsonb NOT NULL DEFAULT '{}',
    ADD CONSTRAINT selfhost_join_tokens_scope_kind_check CHECK (scope_kind IN ('account','team','global')) NOT VALID,
    ADD CONSTRAINT selfhost_join_tokens_maker CHECK ((scope_kind='global')=(operator_id IS NOT NULL) AND (scope_kind='global')=(created_by IS NULL)) NOT VALID,
    ADD CONSTRAINT selfhost_join_tokens_operator FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
