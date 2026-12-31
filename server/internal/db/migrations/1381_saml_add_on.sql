-- +goose Up
-- Company sign-in with OIDC and directory sync are part of the Team plan; SAML is the one add-on.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspaces
 DROP CONSTRAINT billing_workspaces_addon_check,
 ADD CONSTRAINT billing_workspaces_addon_check CHECK (addon IS NULL OR addon = 'saml') NOT VALID;
ALTER TABLE paperboat.billing_workspace_grants
 DROP CONSTRAINT billing_workspace_grants_kind_check,
 ADD CONSTRAINT billing_workspace_grants_kind_check
  CHECK (kind IN ('bandwidth','throttle_lift','machines','publications','browser_terminals','raw_tunnels','seats','viewers_per_terminal','saml','public_browser')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
