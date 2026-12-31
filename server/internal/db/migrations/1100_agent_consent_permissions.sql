-- +goose Up
-- What the person allowed an AI agent to change when they signed it in; its authorization starts with it.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.agent_consents ADD COLUMN write_toolsets text[] NOT NULL DEFAULT '{}';

-- +goose Down
-- Forward only (zero users).
SELECT 1;
