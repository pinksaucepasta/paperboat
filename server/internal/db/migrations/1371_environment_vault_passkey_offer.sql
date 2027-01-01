-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The console offers a passkey once: false until the person answered, in any browser.
ALTER TABLE paperboat.environment_password_vaults ADD COLUMN passkey_offer_answered boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE paperboat.environment_password_vaults DROP COLUMN passkey_offer_answered;
