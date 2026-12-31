-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Passkeys that sign a person in to the console of a server with its own accounts (user_id), or an operator in to the
-- admin panel (operator_id). credential is the public half and what the browser said about it; no secret is here.
CREATE TABLE paperboat.sign_in_passkeys (
  credential_id text PRIMARY KEY CHECK (credential_id ~ '^[A-Za-z0-9_-]+$' AND char_length(credential_id) <= 1364),
  user_id text REFERENCES paperboat.users(id) ON DELETE CASCADE,
  operator_id text REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE,
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
  credential jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz,
  CHECK (num_nonnulls(user_id, operator_id) = 1)
);
CREATE INDEX sign_in_passkeys_user ON paperboat.sign_in_passkeys(user_id);
CREATE INDEX sign_in_passkeys_operator ON paperboat.sign_in_passkeys(operator_id);

-- What a browser was asked to sign: used once, for one purpose, and for adding by the one it was made for.
CREATE TABLE paperboat.passkey_challenges (
  challenge text PRIMARY KEY,
  app text NOT NULL CHECK (app IN ('console', 'admin')),
  owner_id text NOT NULL, -- who adds a passkey; '' for signing in
  session jsonb NOT NULL,
  expires_at timestamptz NOT NULL
);
CREATE INDEX passkey_challenges_expires ON paperboat.passkey_challenges(expires_at);

-- +goose Down
DROP TABLE paperboat.passkey_challenges;
DROP TABLE paperboat.sign_in_passkeys;
