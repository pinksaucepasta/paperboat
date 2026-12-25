-- +goose Up
-- The GitHub accounts a person connected, by GitHub's own number for the account: a login can be renamed. One GitHub
-- account belongs to one person. github_oauth_tokens held one account per person and knew only the login, so its
-- connections are made again; the table goes once no running server reads it.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.github_accounts (
 account_id bigint PRIMARY KEY CHECK (account_id > 0),
 user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
 login text NOT NULL CHECK (login <> ''),
 token_ciphertext bytea NOT NULL,
 refresh_token_ciphertext bytea,
 scopes text[] NOT NULL DEFAULT '{}',
 expires_at timestamptz,
 refresh_expires_at timestamptz,
 last_validated_at timestamptz NOT NULL DEFAULT now(),
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX github_accounts_user ON paperboat.github_accounts (user_id, created_at);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.github_accounts;
