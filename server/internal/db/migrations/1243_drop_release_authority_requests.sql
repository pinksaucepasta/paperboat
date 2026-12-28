-- +paperboat post-deploy
-- +goose Up
-- Nothing reads or writes release_authority_requests now that release_authority_bundles is gone.
-- Post-deploy so a previous server build drains before the table is dropped.
SET lock_timeout = '5s';
DROP TABLE IF EXISTS paperboat.release_authority_requests;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
