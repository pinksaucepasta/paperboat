-- +goose Up
-- As 1023, for recipes and named ENV vaults.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.environment_named_vault_wraps
 DROP CONSTRAINT environment_named_vault_wraps_wrapped_check,
 ADD CONSTRAINT environment_named_vault_wraps_wrapped_check CHECK (octet_length(wrapped) BETWEEN 1 AND 1168) NOT VALID;
ALTER TABLE paperboat.recipe_vault_wraps
 DROP CONSTRAINT recipe_vault_wraps_wrapped_check,
 ADD CONSTRAINT recipe_vault_wraps_wrapped_check CHECK (octet_length(wrapped) BETWEEN 1 AND 1168) NOT VALID;
ALTER TABLE paperboat.recipe_machine_keys
 DROP CONSTRAINT recipe_machine_keys_sealed_check,
 ADD CONSTRAINT recipe_machine_keys_sealed_check CHECK (octet_length(sealed) BETWEEN 1 AND 1168) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
