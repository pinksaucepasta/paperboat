-- +goose Up
-- A machine whose daemon reported that no relay answers it: since when, and when it last said so. One row per
-- machine, removed by the next report with an answer. Display data for the console only.
SET lock_timeout = '5s';
CREATE TABLE paperboat.machine_relay_silence (
    machine_id  text        PRIMARY KEY REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    since       timestamptz NOT NULL,
    reported_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE paperboat.machine_relay_silence;
