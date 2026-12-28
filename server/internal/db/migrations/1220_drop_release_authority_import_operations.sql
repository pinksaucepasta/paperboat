-- +paperboat post-deploy
-- +goose Up
-- Optional release-authority signing is removed; nothing else reads or references this table.
-- Post-deploy in case a previous server build had release-authority endpoints mounted before draining.
SET lock_timeout = '5s';
DROP TABLE IF EXISTS paperboat.release_authority_import_operations;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
