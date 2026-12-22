-- +goose Up
-- Recipe reach names services as policy rules do (598). NOT VALID: 603 validates.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.recipe_reach_rules DROP CONSTRAINT recipe_reach_rules_target_kind_check,
 ADD CONSTRAINT recipe_reach_rules_target_kind_check CHECK (target_kind IN ('all_machines', 'machine', 'tag', 'preview', 'tunnel',
  'env', 'service', 'machine_services', 'all_services')) NOT VALID;

-- +goose Down
-- Forward only.
