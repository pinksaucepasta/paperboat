-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A deleted account's personal folder goes.
-- +goose StatementBegin
CREATE FUNCTION paperboat.cleanup_account_folder() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.queue_storage_cleanup(paperboat.workspace_folder('personal:' || OLD.id));
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER users_storage_cleanup AFTER UPDATE OF status ON paperboat.users
 FOR EACH ROW WHEN (OLD.status <> 'deleted' AND NEW.status = 'deleted') EXECUTE FUNCTION paperboat.cleanup_account_folder();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER users_storage_cleanup ON paperboat.users;
DROP FUNCTION paperboat.cleanup_account_folder();
