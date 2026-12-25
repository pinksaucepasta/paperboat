-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.browser_terminal_tickets VALIDATE CONSTRAINT browser_terminal_ticket_resource;
ALTER TABLE paperboat.browser_terminal_tickets VALIDATE CONSTRAINT browser_terminal_ticket_principal;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'browser share tickets are forward-only'; END $$;
-- +goose StatementEnd
