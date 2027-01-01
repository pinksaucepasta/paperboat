-- +goose Up
-- A terminal shared by email is opened from pb with the same single-use ticket as in the browser, bound to pb's own
-- sign-in. A ticket has exactly one principal, and pb's only watches or types.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.browser_terminal_tickets ADD COLUMN cli_client_session_id text;
ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE NOT VALID;
ALTER TABLE paperboat.browser_terminal_tickets DROP CONSTRAINT browser_terminal_ticket_principal;
ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_ticket_principal CHECK (
    (user_id IS NOT NULL AND browser_session_id IS NOT NULL AND cli_client_session_id IS NULL AND guest_session_id IS NULL)
    OR (user_id IS NOT NULL AND browser_session_id IS NULL AND cli_client_session_id IS NOT NULL AND guest_session_id IS NULL AND role IN ('viewer', 'interactive'))
    OR (user_id IS NULL AND browser_session_id IS NULL AND cli_client_session_id IS NULL AND guest_session_id IS NOT NULL AND role IN ('viewer', 'interactive'))
    OR (user_id IS NULL AND browser_session_id IS NULL AND cli_client_session_id IS NULL AND guest_session_id IS NULL AND role = 'recording' AND recording_share_id IS NOT NULL)
) NOT VALID;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'pb terminal tickets are forward-only'; END $$;
-- +goose StatementEnd
