-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A waiting send removed before its files were deleted (account deletion, retention) leaves them on the server's storage.
-- +goose StatementBegin
CREATE FUNCTION paperboat.cleanup_waiting_files() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.stored_prefix || '/' = paperboat.workspace_folder(OLD.team_id) THEN
  PERFORM paperboat.queue_storage_cleanup(OLD.stored_prefix || '/v1/files/' || OLD.request_id || '/');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_inbox_storage_cleanup AFTER DELETE ON paperboat.team_inbox_requests
 FOR EACH ROW WHEN (OLD.stored_prefix IS NOT NULL AND OLD.stored_deleted_at IS NULL) EXECUTE FUNCTION paperboat.cleanup_waiting_files();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER team_inbox_storage_cleanup ON paperboat.team_inbox_requests;
DROP FUNCTION paperboat.cleanup_waiting_files();
