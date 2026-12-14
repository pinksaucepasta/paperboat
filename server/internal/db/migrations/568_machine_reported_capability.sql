-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The protocol (X-Paperboat-Protocol) and capability version (shared/capver) each machine's runtime sent with its latest
-- runtime observation, next to reporter_version (180): a transport or wire change that ships next to the old one is
-- chosen only for machines that report support. Prior art: headscale keeps each node's capability version on the node
-- (~/ref/headscale hscontrol/types/node.go:259 Node.CapVer, set from MapRequest.Version only when it changed,
-- hscontrol/state/state.go:5667); it holds it in memory, stored here so every server process and the operator read it.
-- Nullable, no backfill: NULL is "not reported yet", filled by the machine's next heartbeat, whose existing UPDATE
-- writes it only on change.
ALTER TABLE paperboat.user_machines
    ADD COLUMN reporter_protocol_version integer,
    ADD COLUMN reporter_capability_version integer;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machines DROP COLUMN reporter_capability_version, DROP COLUMN reporter_protocol_version;
