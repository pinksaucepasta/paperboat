-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.browser_terminal_tickets VALIDATE CONSTRAINT browser_terminal_tickets_cli_client_session_id_fkey;
ALTER TABLE paperboat.browser_terminal_tickets VALIDATE CONSTRAINT browser_terminal_ticket_principal;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'pb terminal tickets are forward-only'; END $$;
-- +goose StatementEnd
