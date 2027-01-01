-- +goose Up
-- A machine can be given ENV once its key is registered, which is after it was added: whoever has their ENV open hears it.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_environment_host_key() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.machine_id], 'inventory');
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER environment_vault_hosts_publish AFTER INSERT OR UPDATE ON paperboat.environment_vault_hosts
    FOR EACH ROW EXECUTE FUNCTION paperboat.publish_environment_host_key();

-- +goose Down
DROP TRIGGER environment_vault_hosts_publish ON paperboat.environment_vault_hosts;
DROP FUNCTION paperboat.publish_environment_host_key();
