-- +goose Up
-- The console's encrypted channel to one machine (its Inbox): the same single-use browser ticket as a terminal,
-- inspector or recording channel, bound to one machine (role 'machine', an account principal, no terminal session).
-- The constraints are replaced NOT VALID and validated in 711.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.browser_terminal_tickets ADD COLUMN machine_id text;
ALTER TABLE paperboat.browser_terminal_tickets DROP CONSTRAINT browser_terminal_tickets_role_check;
ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_role_check
    CHECK (role IN ('owner', 'viewer', 'interactive', 'inspector', 'recording', 'machine')) NOT VALID;
ALTER TABLE paperboat.browser_terminal_tickets DROP CONSTRAINT browser_terminal_ticket_resource;
ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_ticket_resource CHECK (
    (role NOT IN ('inspector', 'recording', 'machine') AND terminal_session_id IS NOT NULL AND inspector_credential_id IS NULL AND recording_id IS NULL AND machine_id IS NULL)
    OR (role = 'inspector' AND terminal_session_id IS NULL AND inspector_credential_id IS NOT NULL AND guest_session_id IS NULL AND recording_id IS NULL AND machine_id IS NULL)
    OR (role = 'recording' AND terminal_session_id IS NULL AND inspector_credential_id IS NULL AND guest_session_id IS NULL AND recording_id IS NOT NULL AND machine_id IS NULL)
    OR (role = 'machine' AND terminal_session_id IS NULL AND inspector_credential_id IS NULL AND guest_session_id IS NULL AND recording_id IS NULL AND machine_id IS NOT NULL)
) NOT VALID;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'browser machine tickets are forward-only'; END $$;
-- +goose StatementEnd
