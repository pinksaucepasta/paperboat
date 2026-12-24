-- +goose Up
SET LOCAL lock_timeout = '5s';
-- One update of the whole installation. Only one runs at a time.
CREATE TABLE paperboat.installation_updates (
 run_id text PRIMARY KEY CHECK (run_id ~ '^upd_[A-Za-z0-9_-]{8,60}$'),
 version text NOT NULL CHECK (char_length(version) BETWEEN 1 AND 32),
 state text NOT NULL CHECK (state IN ('running','failed','done','stopped')),
 started_by text NOT NULL, -- an operator, 'schedule' or 'pbh'
 short_stop boolean NOT NULL,
 stop_after_server boolean NOT NULL,
 only_region text NOT NULL DEFAULT '', -- when set, only this region runs now
 hold_seconds integer NOT NULL CHECK (hold_seconds BETWEEN 1 AND 86400),
 traffic_steps integer NOT NULL CHECK (traffic_steps BETWEEN 1 AND 11), -- the new server is watched for the hold in each
 started_at timestamptz NOT NULL,
 finished_at timestamptz
);
CREATE UNIQUE INDEX installation_updates_one ON paperboat.installation_updates ((true)) WHERE state = 'running';
-- What the update does, in this order, one machine a row. A row names a machine of the installation or the node of a pbh.
CREATE TABLE paperboat.installation_update_steps (
 run_id text NOT NULL REFERENCES paperboat.installation_updates(run_id) ON DELETE CASCADE,
 position integer NOT NULL,
 part text NOT NULL CHECK (part IN ('prepare','server','region','console','admin','machine')),
 region text NOT NULL DEFAULT '',
 region_name text NOT NULL DEFAULT '',
 name text NOT NULL,
 machine_id text NOT NULL DEFAULT '',
 node_id text NOT NULL DEFAULT '',
 task text NOT NULL CHECK (task IN ('backup','update')),
 state text NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting','running','watching','updated','restoring','restored','failed','skipped')),
 broke boolean NOT NULL DEFAULT false, -- this machine is why its region goes back
 late boolean NOT NULL DEFAULT false, -- it was off during the update and came back
 attempt integer NOT NULL DEFAULT 0, -- part of the task's id: a report of an earlier try changes nothing
 from_version text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '', -- what runs there now
 message text NOT NULL DEFAULT '',
 changed_at timestamptz NOT NULL,
 healthy_since timestamptz,
 PRIMARY KEY (run_id, position)
);
-- What each machine of the installation last said when it asked for work (shared/installation UpdateReport).
CREATE TABLE paperboat.installation_update_reports (
 machine_id text PRIMARY KEY REFERENCES paperboat.installation_machines(machine_id) ON DELETE CASCADE,
 version text NOT NULL,
 checked_at timestamptz NOT NULL,
 server jsonb
);

-- +goose Down
DROP TABLE paperboat.installation_update_reports;
DROP TABLE paperboat.installation_update_steps;
DROP TABLE paperboat.installation_updates;
