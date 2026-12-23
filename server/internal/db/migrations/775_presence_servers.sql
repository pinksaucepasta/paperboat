-- +goose Up
-- One row per running server process, refreshed every few seconds (metering.FlushPresence): it vouches for every machine
-- whose events wait the process holds (user_machines.presence_server), so that a machine that only stays connected writes
-- nothing. Prior art: NetBird management/server/store/sql_store_peer_connection.go writes a peer's status when its stream
-- opens and closes, not in between.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.presence_servers (
  id text PRIMARY KEY,
  seen_at timestamptz NOT NULL
);

-- +goose Down
-- Forward only.
