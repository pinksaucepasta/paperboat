-- +goose Up
-- small-table: the table is created in this migration, so it is empty while its indexes are built.
-- Sends to an app are held on the sender's machine until the app collects them; this records where to look.
-- A new, empty table: its foreign keys take only brief share locks on the parents. Rows expire after 30 minutes and
-- are deleted when the app lists its deliveries or collects one; parent deletes cascade.
SET lock_timeout = '5s';

CREATE TABLE paperboat.app_deliveries (
    id text PRIMARY KEY,
    user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
    app_session_id text NOT NULL REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE,
    source_machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    batch_id text NOT NULL CHECK (octet_length(batch_id) BETWEEN 1 AND 128),
    file_count integer NOT NULL CHECK (file_count BETWEEN 1 AND 10000),
    total_bytes bigint NOT NULL CHECK (total_bytes >= 0),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    UNIQUE (app_session_id, source_machine_id, batch_id)
);
CREATE INDEX app_deliveries_source_machine ON paperboat.app_deliveries (source_machine_id);
CREATE INDEX app_deliveries_expiry ON paperboat.app_deliveries (expires_at);

-- +goose Down
DROP TABLE paperboat.app_deliveries;
