-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.sign_in_provider_trips VALIDATE CONSTRAINT sign_in_provider_trips_purpose_check;
ALTER TABLE paperboat.billing_workspaces VALIDATE CONSTRAINT billing_workspaces_addon_check;
ALTER TABLE paperboat.billing_workspace_grants VALIDATE CONSTRAINT billing_workspace_grants_kind_check;

-- +goose Down
SELECT 1;
