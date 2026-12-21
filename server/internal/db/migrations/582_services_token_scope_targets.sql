-- +goose Up
-- API token scopes name services as policy rules do (581). NOT VALID: 586 validates.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.api_token_scope_rules DROP CONSTRAINT api_token_scope_rules_target_kind_check,
 ADD CONSTRAINT api_token_scope_rules_target_kind_check CHECK (target_kind IN ('all_machines', 'machine', 'tag', 'preview', 'tunnel',
  'env', 'service', 'machine_services', 'all_services')) NOT VALID;

-- +goose Down
-- Forward only.
