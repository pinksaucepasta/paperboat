-- +goose Up
SET lock_timeout = '5s';
DROP TABLE paperboat.github_oauth_tokens;

-- +goose Down
SET lock_timeout = '5s';
CREATE TABLE paperboat.github_oauth_tokens (
    user_id text PRIMARY KEY REFERENCES paperboat.users(id),
    token_ciphertext bytea NOT NULL,
    scopes text[] DEFAULT '{}'::text[] NOT NULL,
    expires_at timestamp with time zone,
    refresh_expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    last_validated_at timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    refresh_token_ciphertext bytea,
    provider_account_login text DEFAULT ''::text NOT NULL
);
