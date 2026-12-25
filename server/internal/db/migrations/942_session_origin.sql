-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Where a browser is signed in, for the person's own list. Filled on a server with its own accounts.
ALTER TABLE paperboat.sessions ADD COLUMN client text NOT NULL DEFAULT '', ADD COLUMN address text NOT NULL DEFAULT '', ADD COLUMN last_seen_at timestamptz;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.sessions DROP COLUMN client, DROP COLUMN address, DROP COLUMN last_seen_at;
