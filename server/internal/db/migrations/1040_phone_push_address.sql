-- +goose Up
-- Where the server wakes a phone's closed app when files wait for it (internal/phonewake). A nullable column without a
-- default changes only the catalogue.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.phones ADD COLUMN push_address text;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
