-- +goose Up
-- DDL only. The switch that kept mail back is gone, and with it the state 'recorded'. A server that still runs with
-- it cannot write that state from here on, so the next two steps meet no new row of it.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.transactional_mail_outbox DROP CONSTRAINT transactional_mail_outbox_state_check,
 ADD CONSTRAINT transactional_mail_outbox_state_check CHECK
  (state IN ('queued','sent','failed','cancelled')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
