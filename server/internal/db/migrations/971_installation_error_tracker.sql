-- +goose Up
SET LOCAL lock_timeout = '5s';
-- What the error tracker answered so far: what an issue is new, back or frequent against.
ALTER TABLE paperboat.installation_health ADD COLUMN errors jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE paperboat.installation_health DROP COLUMN errors;
