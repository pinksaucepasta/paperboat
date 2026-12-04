-- +goose Up
-- Data only: machines whose home policy already had a src ["*"] deny before 542 take the switches it gives now (542
-- refreshes them only on the next policy save or owner change). Bounded: one statement over the rows that differ.
SET LOCAL lock_timeout = '5s';
SELECT paperboat.refresh_machine_switches(ARRAY(SELECT id FROM paperboat.user_machines
 WHERE deleted_at IS NULL AND revoked_at IS NULL
   AND configured_capabilities IS DISTINCT FROM paperboat.machine_switches(id, configured_capabilities)));

-- +goose Down
-- Forward only.
