-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A passkey is offered once after a sign-in with the password: false until the person answered, in any browser.
ALTER TABLE paperboat.user_credentials ADD COLUMN passkey_offer_answered boolean NOT NULL DEFAULT false;
ALTER TABLE paperboat.operator_accounts ADD COLUMN passkey_offer_answered boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE paperboat.operator_accounts DROP COLUMN passkey_offer_answered;
ALTER TABLE paperboat.user_credentials DROP COLUMN passkey_offer_answered;
