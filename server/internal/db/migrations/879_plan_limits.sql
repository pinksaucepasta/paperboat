-- +goose Up
-- What each plan includes, changed in the admin panel; the server fills in its starting values.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.billing_plan_limits (
    plan text PRIMARY KEY CHECK (plan IN ('free','pro','team')),
    limits jsonb NOT NULL CHECK (jsonb_typeof(limits) = 'object'),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT now()
);
-- The traffic for one seat this period began with (one seat for a personal workspace): a lower plan counts from the next.
ALTER TABLE paperboat.billing_workspace_usage_periods ADD COLUMN seat_bytes bigint;
-- What an operator's change is called is written in one place (server/ee/billing, recordOperatorResult).
ALTER TABLE paperboat.billing_operator_operations DROP CONSTRAINT billing_operator_operations_operation_type_check;
-- correlation_id has a unique index already.
DROP INDEX IF EXISTS paperboat.diagnostic_upload_intents_correlation;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspace_usage_periods DROP COLUMN seat_bytes;
DROP TABLE paperboat.billing_plan_limits;
