-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The protocol and capability version (shared/capver) from each machine's latest runtime observation: a new transport
-- or wire change is chosen only for machines that report support. Stored so every server process reads it. NULL is
-- "not reported yet", filled by the next heartbeat, whose UPDATE writes it only on change.
ALTER TABLE paperboat.user_machines
    ADD COLUMN reporter_protocol_version integer,
    ADD COLUMN reporter_capability_version integer;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machines DROP COLUMN reporter_capability_version, DROP COLUMN reporter_protocol_version;
