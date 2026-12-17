-- +goose Up
-- Moves team_inbox for the recipient's machines when a request arrives or its status changes (one writer: this
-- trigger covers every insert and status update; a write that leaves the status as it was publishes nothing).
SET lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_team_inbox() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP = 'UPDATE' AND OLD.status IS NOT DISTINCT FROM NEW.status THEN
  RETURN NULL;
 END IF;
 PERFORM paperboat.publish_machine_topic(coalesce((SELECT array_agg(m.id) FROM paperboat.user_machines m
  WHERE m.user_id=NEW.recipient_account AND m.deleted_at IS NULL AND m.revoked_at IS NULL), '{}'::text[]), 'team_inbox');
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_inbox_topic AFTER INSERT OR UPDATE OF status ON paperboat.team_inbox_requests
 FOR EACH ROW EXECUTE FUNCTION paperboat.publish_team_inbox();
-- +goose Down
SET lock_timeout = '5s';
DROP TRIGGER team_inbox_topic ON paperboat.team_inbox_requests;
DROP FUNCTION paperboat.publish_team_inbox();
