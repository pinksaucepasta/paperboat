-- +goose Up
SET LOCAL lock_timeout = '5s';
-- "Hide my email": the console and the phone app show a stand-in for the account's own address.
ALTER TABLE paperboat.users ADD COLUMN hide_email boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.users DROP COLUMN hide_email;
