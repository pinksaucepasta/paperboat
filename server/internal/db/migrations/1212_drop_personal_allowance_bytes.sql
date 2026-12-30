-- +goose Up
SET lock_timeout = '5s';
ALTER TABLE paperboat.billing_operator_policy DROP COLUMN personal_allowance_bytes;

-- +goose Down
SET lock_timeout = '5s';
ALTER TABLE paperboat.billing_operator_policy ADD COLUMN personal_allowance_bytes bigint;
ALTER TABLE paperboat.billing_operator_policy ADD CONSTRAINT billing_operator_policy_personal_allowance_bytes_check CHECK (((personal_allowance_bytes IS NULL) OR (personal_allowance_bytes >= 0))) NOT VALID;
