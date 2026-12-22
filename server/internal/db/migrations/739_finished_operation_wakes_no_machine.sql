-- +goose Up
-- Every finished transfer or operation moved its machine's machine_access topic: after each `pb send` the receiver asked
-- for the withdrawn credentials and published its SSH keys again (3 requests), and the credential it was told about is one
-- its own client had already put down. As with the relay fence (520), a session its client reports finished tells nobody.
-- The host hears of it with its next check; any other end (revoked, removed, permission lost) is told at once as before.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_access_sessions() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM paperboat.publish_access_session_topic(ARRAY(SELECT DISTINCT user_machine_id FROM new_sessions));
  ELSE
    PERFORM paperboat.publish_access_session_topic(ARRAY(SELECT DISTINCT c.user_machine_id FROM (
      SELECT id, user_machine_id, state FROM new_sessions
       WHERE (state = 'revoked' AND revocation_reason IN ('transfer_finished', 'operation_ended')) IS NOT TRUE
      EXCEPT SELECT id, user_machine_id, state FROM old_sessions) c));
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose Down
-- Forward only.
