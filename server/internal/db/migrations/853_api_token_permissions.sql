-- +goose Up
-- What a limited API token (scope is not null) may do beside its machine actions, by area: {"machines": "read"}. A token
-- with permissions and no machine actions has an empty scope.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.api_tokens ADD COLUMN permissions jsonb NOT NULL DEFAULT '{}';

-- +goose Down
-- Forward only.
