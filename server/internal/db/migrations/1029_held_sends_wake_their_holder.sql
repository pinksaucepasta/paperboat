-- +goose Up
-- The machine that keeps a held send's files hears (topic stored_files) when the send changes, so it hands them over or
-- deletes them, and when the computer they are for comes online. The recipient's machines have nothing to fetch for it.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_stored_files() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP = 'UPDATE' AND OLD.status IS NOT DISTINCT FROM NEW.status AND OLD.stored_uploaded IS NOT DISTINCT FROM NEW.stored_uploaded
    AND OLD.stored_prefix IS NOT DISTINCT FROM NEW.stored_prefix THEN
  RETURN NULL;
 END IF;
 IF NEW.held_machine_id IS NOT NULL THEN
  IF TG_OP = 'UPDATE' THEN
   PERFORM paperboat.publish_machine_topic(ARRAY[NEW.held_machine_id], 'stored_files');
  END IF;
 ELSIF NEW.stored_prefix IS NOT NULL AND NEW.stored_uploaded AND NEW.status='approved' THEN
  PERFORM paperboat.publish_machine_topic(coalesce((SELECT array_agg(m.id) FROM paperboat.user_machines m
   WHERE m.user_id=NEW.recipient_account AND m.deleted_at IS NULL AND m.revoked_at IS NULL), '{}'::text[]), 'stored_files');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_held_files() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE holders text[];
BEGIN
 SELECT array_agg(DISTINCT r.held_machine_id) INTO holders FROM paperboat.team_inbox_requests r
  WHERE r.stored_machine_id=NEW.id AND r.held_machine_id IS NOT NULL AND r.status IN ('approved','consumed');
 IF holders IS NOT NULL THEN
  PERFORM paperboat.publish_machine_topic(holders, 'stored_files');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_publish_held_files AFTER UPDATE OF online, observed_capabilities ON paperboat.user_machines
 FOR EACH ROW WHEN (NEW.online AND (NOT OLD.online OR OLD.observed_capabilities IS DISTINCT FROM NEW.observed_capabilities))
 EXECUTE FUNCTION paperboat.publish_held_files();

-- +goose Down
-- Forward only.
