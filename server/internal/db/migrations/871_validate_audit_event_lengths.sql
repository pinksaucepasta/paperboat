-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.audit_events VALIDATE CONSTRAINT audit_events_reason_length, VALIDATE CONSTRAINT audit_events_note_length,
 VALIDATE CONSTRAINT audit_events_result_known;

-- +goose Down
-- Forward only.
