-- +goose Up
-- An operator's next authenticator, until its first code proves it: the present one keeps working meanwhile.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.operator_totp ADD COLUMN next_secret_cipher bytea, ADD COLUMN next_expires_at timestamptz;

-- +goose Down
ALTER TABLE paperboat.operator_totp DROP COLUMN next_secret_cipher, DROP COLUMN next_expires_at;
