-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Objects on the server's own storage are the server's to delete. When the rows that named them go, the triggers of 933
-- to 936 note the folder here, in the same transaction; the retention worker empties it and then removes the note. Only a
-- workspace's folder, or one recording's or waiting send's inside it, can be noted.
CREATE TABLE paperboat.storage_cleanup (
    prefix text PRIMARY KEY CHECK (prefix ~ '^workspaces/[0-9a-f]{64}/(v1/(recordings|files)/[^/]+/)?$'),
    queued_at timestamptz NOT NULL DEFAULT now()
);
-- +goose StatementBegin
-- The folder of a workspace (teambucket.workspacePrefix).
CREATE FUNCTION paperboat.workspace_folder(scope text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
 SELECT 'workspaces/' || encode(sha256(convert_to(scope, 'UTF8')), 'hex') || '/'
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.queue_storage_cleanup(folder text) RETURNS void LANGUAGE sql AS $$
 INSERT INTO paperboat.storage_cleanup(prefix) VALUES(folder) ON CONFLICT (prefix) DO UPDATE SET queued_at = now()
$$;
-- +goose StatementEnd
-- A recording's archive stays where its first upload link pointed: the server's storage, or the workspace's own bucket.
ALTER TABLE paperboat.session_recordings ADD COLUMN archive_on_server boolean NOT NULL DEFAULT false;
-- +goose StatementBegin
CREATE FUNCTION paperboat.cleanup_recording_archive() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.queue_storage_cleanup(paperboat.workspace_folder(OLD.team_id) || 'v1/recordings/' || OLD.id || '/');
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER session_recordings_storage_cleanup AFTER DELETE ON paperboat.session_recordings
 FOR EACH ROW WHEN (OLD.archive_on_server) EXECUTE FUNCTION paperboat.cleanup_recording_archive();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER session_recordings_storage_cleanup ON paperboat.session_recordings;
DROP FUNCTION paperboat.cleanup_recording_archive();
ALTER TABLE paperboat.session_recordings DROP COLUMN archive_on_server;
DROP FUNCTION paperboat.queue_storage_cleanup(text);
DROP FUNCTION paperboat.workspace_folder(text);
DROP TABLE paperboat.storage_cleanup;
