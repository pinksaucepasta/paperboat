-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A plan grant runs until grant_until. While it runs, a Stripe snapshot that is not a live paid subscription is not
-- applied, however old its event: the grant owns the plan until it ends or the customer really pays.
ALTER TABLE paperboat.billing_workspaces ADD COLUMN grant_until timestamptz;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspaces DROP COLUMN grant_until;
