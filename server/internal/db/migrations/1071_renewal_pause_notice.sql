-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspaces
    ADD COLUMN renewal_grace_expired_invoice_id text NOT NULL DEFAULT '';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspaces
    DROP COLUMN renewal_grace_expired_invoice_id;
