-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Each machine's device type (shared/devicetype): device_type_detected is what the daemon last reported at install,
-- device_type_override is what the machine's user picked instead (NULL = Automatic). The effective type is
-- COALESCE(override, detected), computed in Go. Nullable, no backfill: NULL is "not reported" / "automatic".
-- No CHECK constraint: the list lives in shared/devicetype and is validated in Go, so a new type is one code change
-- and an older server never fails a report from a newer daemon.
ALTER TABLE paperboat.user_machines
    ADD COLUMN device_type_detected text,
    ADD COLUMN device_type_override text;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machines DROP COLUMN device_type_override, DROP COLUMN device_type_detected;
