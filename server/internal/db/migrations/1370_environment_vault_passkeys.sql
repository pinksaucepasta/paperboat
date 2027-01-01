-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The passkeys that open an account's vault in the console. wrapped_key opens only with what the passkey itself returns
-- in the browser; it goes with the vault.
CREATE TABLE paperboat.environment_vault_passkeys (
  account_id text NOT NULL REFERENCES paperboat.environment_password_vaults(account_id) ON DELETE CASCADE,
  credential_id text NOT NULL CHECK (credential_id ~ '^[A-Za-z0-9_-]+$' AND char_length(credential_id) <= 1364),
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
  salt bytea NOT NULL CHECK (octet_length(salt) = 32),
  public_key bytea NOT NULL,
  signature bytea NOT NULL CHECK (octet_length(signature) = 64),
  wrapped_key bytea NOT NULL,
  transports text[] NOT NULL DEFAULT '{}' CHECK (cardinality(transports) <= 8),
  created_at timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz,
  PRIMARY KEY (account_id, credential_id)
);

-- +goose Down
DROP TABLE paperboat.environment_vault_passkeys;
