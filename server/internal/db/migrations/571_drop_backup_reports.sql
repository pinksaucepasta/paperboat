-- +paperboat post-deploy
-- +goose Up
-- The Go backup producer and its report endpoint are deleted (production backups are pgBackRest only, deploy/pgbackrest/);
-- no server code names the table. Post-deploy: the previous server still ingested and read it until it is drained.
SET lock_timeout = '5s';
DROP TABLE IF EXISTS paperboat.backup_reports;

-- +goose Down
-- Forward only (zero users): the table is not rebuilt.
SELECT 1;
