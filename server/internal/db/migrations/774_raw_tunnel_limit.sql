-- +goose Up
-- TCP and UDP tunnels have one plan limit, so an operator overrides one kind: raw_tunnels replaces public_tcp and public_udp.
-- Existing rows move in the next migration.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspace_grants DROP CONSTRAINT billing_workspace_grants_kind_check;
ALTER TABLE paperboat.billing_workspace_grants ADD CONSTRAINT billing_workspace_grants_kind_check
    CHECK (kind IN ('bandwidth','throttle_lift','machines','publications','browser_terminals','raw_tunnels','seats','viewers_per_terminal','sso','scim','public_browser')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
