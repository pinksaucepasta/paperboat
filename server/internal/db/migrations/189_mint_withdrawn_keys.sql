-- +goose Up
-- Mint signing keys withdrawn while the server runs: `paperboat-server admin mint-key withdraw` writes a row and
-- notifies paperboat_mint_withdrawn in one transaction, and every server process refuses the key at once. Rows are
-- never deleted: a withdrawn key stays withdrawn.
-- small-table: one row per withdrawn signing key (a handful over the deployment's life).
CREATE TABLE paperboat.mint_withdrawn_keys (
    key_id text PRIMARY KEY CHECK (key_id <> '' AND length(key_id) <= 128),
    actor_user_id text NOT NULL CHECK (actor_user_id <> ''),
    reason text NOT NULL CHECK (reason <> '' AND length(reason) <= 500),
    withdrawn_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE paperboat.mint_withdrawn_keys;
