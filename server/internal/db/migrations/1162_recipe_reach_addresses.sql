-- +goose Up
-- A recipe's reach names addresses of a subnet as policy rules do (1160).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.recipe_reach_rules ADD COLUMN service_range text;

-- +goose Down
-- Forward only.
