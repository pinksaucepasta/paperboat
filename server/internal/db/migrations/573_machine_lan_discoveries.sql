-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The latest on-demand LAN discovery of a machine (pb discover, console Scan): one row per machine. The machine
-- reports its ARP/neighbour table and mDNS answers (at most 1024 neighbours); items are shown for 24 hours after
-- finished_at, and the row goes with the machine.
CREATE TABLE paperboat.machine_lan_discoveries (
    machine_id text PRIMARY KEY REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    requested_at timestamptz NOT NULL,
    requested_by text NOT NULL,
    warm boolean NOT NULL DEFAULT false,
    state text NOT NULL CHECK (state IN ('pending', 'done', 'failed')),
    error text NOT NULL DEFAULT '' CHECK (length(error) <= 512),
    finished_at timestamptz,
    items jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(items) = 'array' AND jsonb_array_length(items) <= 1024)
);

-- +goose Down
-- Forward only.
