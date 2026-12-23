-- +goose Up
-- Every database in use before migration 865 belongs to the full server: a core server never starts on it.
INSERT INTO paperboat.installation_edition(edition) SELECT 'full' WHERE EXISTS(SELECT 1 FROM paperboat.users) ON CONFLICT DO NOTHING;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
