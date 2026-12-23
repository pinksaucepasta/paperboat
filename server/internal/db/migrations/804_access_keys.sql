-- +goose Up
-- Access keys: a script or webhook sender opens a web tunnel or preview that is not open to anyone with one. Only the
-- hash is kept. A key goes with its link (805, 806) and with the account that made it (accountdeletion).
-- browser_machine_credentials, which nothing used, is dropped one deploy later: the server before this one still prunes it.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.access_keys (
    id text PRIMARY KEY,
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    resource_kind text NOT NULL CHECK (resource_kind IN ('tunnel', 'preview')),
    resource_id text NOT NULL,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    created_by text NOT NULL,
    created_at timestamptz NOT NULL,
    last_used_at timestamptz,
    UNIQUE (resource_kind, resource_id, name)
);
CREATE INDEX access_keys_created_by ON paperboat.access_keys (created_by);

-- +goose StatementBegin
CREATE FUNCTION paperboat.delete_access_keys() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  DELETE FROM paperboat.access_keys WHERE resource_kind = TG_ARGV[0] AND resource_id = OLD.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE paperboat.access_keys;
DROP FUNCTION paperboat.delete_access_keys();
