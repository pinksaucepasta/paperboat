-- +paperboat post-deploy
-- +goose Up
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
-- machine_exit_offers says it since 1263. The view is SELECT *, so it goes and comes back around the column.
DROP VIEW paperboat.live_user_machines;
ALTER TABLE paperboat.user_machines DROP COLUMN exit_node_offered;
CREATE VIEW paperboat.live_user_machines AS
 SELECT * FROM paperboat.user_machines WHERE deleted_at IS NULL AND revoked_at IS NULL;

-- +goose Down
-- Forward only.
