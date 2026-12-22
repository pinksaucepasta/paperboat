-- +goose Up
-- Services (subnet routing): policy rules may name service:<machine>/<name> (target_kind service, the service ID),
-- service:<machine>/* (machine_services, the machine ID) and service:* (all_services). NOT VALID: 603 validates.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_policy_rules DROP CONSTRAINT workspace_policy_rules_target_kind_check,
 ADD CONSTRAINT workspace_policy_rules_target_kind_check CHECK (target_kind IN ('all_machines', 'machine', 'tag', 'preview', 'tunnel',
  'env', 'service', 'machine_services', 'all_services')) NOT VALID,
 -- What a service: rule named when it was saved. A deny holds for the port or host itself, so publishing it again, or under
 -- another name, is no way around it.
 ADD COLUMN service_machine text, ADD COLUMN service_kind text, ADD COLUMN service_target text, ADD COLUMN service_port integer;

-- +goose Down
-- Forward only.
