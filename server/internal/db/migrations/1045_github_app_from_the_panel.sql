-- +goose Up
-- The GitHub App an admin of a self-hosted server made in the admin panel: at most one, its secrets encrypted. And the way
-- to GitHub and back while it is made: used once, by the operator session that began it.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.github_app (
 only_one boolean PRIMARY KEY DEFAULT true CHECK (only_one),
 app_id bigint NOT NULL CHECK (app_id > 0),
 slug text NOT NULL CHECK (char_length(slug) BETWEEN 1 AND 99),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 256),
 client_id text NOT NULL CHECK (char_length(client_id) BETWEEN 1 AND 256),
 client_secret_ciphertext bytea NOT NULL,
 private_key_ciphertext bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE paperboat.github_app_setups (
 state_hash bytea PRIMARY KEY CHECK (octet_length(state_hash) = 32),
 session_hash bytea NOT NULL CHECK (octet_length(session_hash) = 32),
 expires_at timestamptz NOT NULL
);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
