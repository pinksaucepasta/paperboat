-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A deleted team's whole folder goes.
-- +goose StatementBegin
CREATE FUNCTION paperboat.cleanup_team_folder() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.queue_storage_cleanup(paperboat.workspace_folder(OLD.team_id));
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER teams_storage_cleanup AFTER UPDATE OF deleted_at ON paperboat.teams
 FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL) EXECUTE FUNCTION paperboat.cleanup_team_folder();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER teams_storage_cleanup ON paperboat.teams;
DROP FUNCTION paperboat.cleanup_team_folder();
