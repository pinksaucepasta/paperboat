-- +goose Up
-- A terminal ends on several paths (its shell exits, the host is gone). One that nobody asked to close is recorded
-- here, once per run of it; a person's close or delete is recorded by the request itself.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.record_terminal_ended() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat,pg_catalog AS $$
BEGIN
 INSERT INTO paperboat.audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,idempotency_key,metadata)
 VALUES('event_'||gen_random_uuid()::text,NEW.owner_account,'system','terminal.ended','terminal_session',NEW.id,
  'terminal.ended:'||NEW.id||':'||coalesce(NEW.runtime_generation,0),jsonb_build_object('reason',coalesce(NEW.closed_reason,'exited')))
 ON CONFLICT(event_type,resource_type,resource_id,idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machine_terminal_session_ended AFTER UPDATE OF closed_at ON paperboat.user_machine_terminal_sessions
 FOR EACH ROW WHEN (OLD.closed_at IS NULL AND NEW.closed_at IS NOT NULL AND NEW.desired_state='open')
 EXECUTE FUNCTION paperboat.record_terminal_ended();
