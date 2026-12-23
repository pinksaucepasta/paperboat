-- +goose Up
-- A recording shared by link (at most one share each). The link's secret stays behind its "#": the server holds it only
-- sealed to the recording key, and the recording's data key and name only under that secret, so it opens none of them.
-- machine_id is the recording's: a removed machine's shares go with it, on every path that removes one.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.recording_shares (
    id text PRIMARY KEY CHECK (id ~ '^rsh_[A-Za-z0-9_-]{22}$'),
    recording_id text NOT NULL UNIQUE REFERENCES paperboat.session_recordings(id) ON DELETE CASCADE,
    machine_id text NOT NULL,
    created_by text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
    audience text NOT NULL CHECK (audience IN ('public', 'specific_emails')),
    allowed_emails text[] NOT NULL DEFAULT '{}' CHECK (cardinality(allowed_emails) <= 100 AND array_position(allowed_emails, NULL::text) IS NULL),
    expires_at timestamptz,
    secret_sealed bytea NOT NULL CHECK (octet_length(secret_sealed) = 80),
    key_sealed bytea NOT NULL CHECK (octet_length(key_sealed) = 60),
    name_sealed bytea CHECK (octet_length(name_sealed) BETWEEN 1 AND 512),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((audience = 'specific_emails') = (cardinality(allowed_emails) > 0))
);
CREATE INDEX recording_shares_machine ON paperboat.recording_shares (machine_id);
CREATE INDEX recording_shares_created_by ON paperboat.recording_shares (created_by);

-- +goose StatementBegin
CREATE FUNCTION paperboat.end_removed_machine_recording_shares() RETURNS trigger LANGUAGE plpgsql SET search_path TO paperboat, pg_catalog AS $$
BEGIN
 DELETE FROM recording_shares WHERE machine_id = NEW.id;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER removed_machine_ends_recording_shares AFTER UPDATE OF deleted_at, revoked_at ON paperboat.user_machines
    FOR EACH ROW WHEN (NEW.deleted_at IS NOT NULL OR NEW.revoked_at IS NOT NULL) EXECUTE FUNCTION paperboat.end_removed_machine_recording_shares();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER removed_machine_ends_recording_shares ON paperboat.user_machines;
DROP FUNCTION paperboat.end_removed_machine_recording_shares();
DROP TABLE paperboat.recording_shares;
