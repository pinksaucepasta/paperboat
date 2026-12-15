-- +goose Up
-- Sends to a phone are held on the sender's machine until the phone collects them; this records where to look.
-- A new, empty table: its foreign keys take only brief share locks on the parents. Rows expire after 30 minutes and
-- are deleted when the phone lists its deliveries or collects one; parent deletes cascade.
SET lock_timeout = '5s';

CREATE TABLE paperboat.phone_deliveries (
    id text PRIMARY KEY,
    user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
    phone_session_id text NOT NULL REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE,
    source_machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    batch_id text NOT NULL CHECK (octet_length(batch_id) BETWEEN 1 AND 128),
    file_count integer NOT NULL CHECK (file_count BETWEEN 1 AND 10000),
    total_bytes bigint NOT NULL CHECK (total_bytes >= 0),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    UNIQUE (phone_session_id, source_machine_id, batch_id)
);
CREATE INDEX phone_deliveries_source_machine ON paperboat.phone_deliveries (source_machine_id);
CREATE INDEX phone_deliveries_expiry ON paperboat.phone_deliveries (expires_at);

-- +goose Down
DROP TABLE paperboat.phone_deliveries;
