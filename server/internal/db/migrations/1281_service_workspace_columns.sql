-- +goose Up
-- A published service, its name and the front desk of a machine belong to the workspace they were made in, not to the
-- machine: one machine can be in its owner's Personal workspace and shared into teams at once. 1282 fills the owner of
-- the rows that had none (scope machine), 1283 asks for one.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.machine_port_names
 DROP CONSTRAINT machine_port_names_check, -- a machine's service names no owner
 DROP CONSTRAINT machine_port_names_check1; -- every other one does
-- workspace is 'personal' or the team, as the API writes it.
ALTER TABLE paperboat.machine_front_desks ADD COLUMN workspace text NOT NULL DEFAULT 'personal';
ALTER TABLE paperboat.machine_front_desks DROP CONSTRAINT machine_front_desks_pkey, ADD PRIMARY KEY (machine_id, workspace);

-- +goose Down
-- Forward only.
