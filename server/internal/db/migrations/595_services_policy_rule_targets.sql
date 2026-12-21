-- +goose Up
-- Services (subnet routing): policy rules may name service:<machine>/<name> (target_kind service, the service ID),
-- service:<machine>/* (machine_services, the machine ID) and service:* (all_services). NOT VALID: 600 validates.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_policy_rules DROP CONSTRAINT workspace_policy_rules_target_kind_check,
 ADD CONSTRAINT workspace_policy_rules_target_kind_check CHECK (target_kind IN ('all_machines', 'machine', 'tag', 'preview', 'tunnel',
  'env', 'service', 'machine_services', 'all_services')) NOT VALID;

-- +goose Down
-- Forward only.
