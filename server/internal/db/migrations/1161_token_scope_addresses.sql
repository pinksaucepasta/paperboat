-- +goose Up
-- API token scopes name addresses of a subnet as policy rules do (1160).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.api_token_scope_rules ADD COLUMN service_range text;

-- +goose Down
-- Forward only.
