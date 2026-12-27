-- +goose Up
-- A rule may name one IP or range inside a published subnet (service:<machine>/<network>/<ip or cidr>): service_range is
-- that part as the policy file writes it, NULL when the rule is about the whole service.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_policy_rules ADD COLUMN service_range text;

-- +goose Down
-- Forward only.
