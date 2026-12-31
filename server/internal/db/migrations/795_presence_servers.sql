-- +goose Up
-- One row per running server process, refreshed every few seconds (metering.FlushPresence): it vouches for every machine
-- whose events wait it holds (user_machines.presence_server), so a machine that only stays connected writes nothing.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.presence_servers (
  id text PRIMARY KEY,
  seen_at timestamptz NOT NULL
);

-- +goose Down
-- Forward only.
