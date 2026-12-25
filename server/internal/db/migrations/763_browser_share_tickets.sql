-- +goose Up
-- A shared recording's page reads it with the same single-use browser ticket, bound to the share: a visitor who signed
-- in is an account principal as before, and one who did not is admitted by the share alone. The constraints are
-- replaced NOT VALID and validated in 764.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.browser_terminal_tickets ADD COLUMN recording_share_id text;
ALTER TABLE paperboat.browser_terminal_tickets DROP CONSTRAINT browser_terminal_ticket_resource;
ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_ticket_resource CHECK (
    (role NOT IN ('inspector', 'recording', 'machine') AND terminal_session_id IS NOT NULL AND inspector_credential_id IS NULL AND recording_id IS NULL AND recording_share_id IS NULL AND machine_id IS NULL)
    OR (role = 'inspector' AND terminal_session_id IS NULL AND inspector_credential_id IS NOT NULL AND guest_session_id IS NULL AND recording_id IS NULL AND recording_share_id IS NULL AND machine_id IS NULL)
    OR (role = 'recording' AND terminal_session_id IS NULL AND inspector_credential_id IS NULL AND guest_session_id IS NULL AND recording_id IS NOT NULL AND machine_id IS NULL)
    OR (role = 'machine' AND terminal_session_id IS NULL AND inspector_credential_id IS NULL AND guest_session_id IS NULL AND recording_id IS NULL AND recording_share_id IS NULL AND machine_id IS NOT NULL)
) NOT VALID;
ALTER TABLE paperboat.browser_terminal_tickets DROP CONSTRAINT browser_terminal_ticket_principal;
ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_ticket_principal CHECK (
    (user_id IS NOT NULL AND browser_session_id IS NOT NULL AND guest_session_id IS NULL)
    OR (user_id IS NULL AND browser_session_id IS NULL AND guest_session_id IS NOT NULL AND role IN ('viewer', 'interactive'))
    OR (user_id IS NULL AND browser_session_id IS NULL AND guest_session_id IS NULL AND role = 'recording' AND recording_share_id IS NOT NULL)
) NOT VALID;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'browser share tickets are forward-only'; END $$;
-- +goose StatementEnd
