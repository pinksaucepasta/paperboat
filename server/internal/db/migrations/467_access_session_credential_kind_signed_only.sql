-- +goose Up
-- The only credential kind is control_plane_signed. Added NOT VALID; 468 validates it.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_access_sessions DROP CONSTRAINT user_machine_access_sessions_credential_kind_check;
ALTER TABLE paperboat.user_machine_access_sessions ADD CONSTRAINT user_machine_access_sessions_credential_kind_check
  CHECK (credential_kind = 'control_plane_signed') NOT VALID;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION '467 is forward-only: the removed external_issuer kind is not coming back'; END $$;
-- +goose StatementEnd
