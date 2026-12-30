-- +goose Up
-- Files waiting in storage for a team's machine wake that machine, whoever enrolled it: their recipient is the person who
-- sent them. Changes publish_stored_files of 1029 in the destination_machine_id condition only.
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
   WHERE (m.user_id=NEW.recipient_account OR m.id=NEW.destination_machine_id) AND m.deleted_at IS NULL AND m.revoked_at IS NULL), '{}'::text[]), 'stored_files');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
