-- +goose Up
-- Public UDP tunnels have their own plan limit, so an operator can override it like public_tcp.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspace_grants DROP CONSTRAINT billing_workspace_grants_kind_check;
ALTER TABLE paperboat.billing_workspace_grants ADD CONSTRAINT billing_workspace_grants_kind_check
    CHECK (kind IN ('bandwidth','throttle_lift','machines','publications','browser_terminals','public_tcp','public_udp','seats','viewers_per_terminal','sso','scim','public_browser')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
