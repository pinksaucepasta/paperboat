-- +goose Up
-- Everything sealed to an X25519 key: no client opens the old format any more (zero users), and a kept vault would stop
-- its owner from making a new one. Recordings stay listed without their name; waiting files expire, so the normal cleanup
-- deletes them from the bucket.
SET LOCAL lock_timeout = '5s';
DELETE FROM paperboat.environment_vault_layers;
DELETE FROM paperboat.environment_vault_hosts;
DELETE FROM paperboat.environment_vault_scopes;
DELETE FROM paperboat.environment_vault_personal_rotations;
DELETE FROM paperboat.environment_vault_personal_epochs;
DELETE FROM paperboat.environment_vault_operations;
DELETE FROM paperboat.environment_vault_teams;
DELETE FROM paperboat.environment_password_vaults;
DELETE FROM paperboat.environment_vault_account_configurations;
DELETE FROM paperboat.environment_named_vaults;
DELETE FROM paperboat.recipe_machine_keys;
UPDATE paperboat.recipes SET public_key = NULL WHERE public_key IS NOT NULL;
UPDATE paperboat.recipe_machines SET public_key = NULL WHERE public_key IS NOT NULL;
DELETE FROM paperboat.recording_shares;
DELETE FROM paperboat.recording_keys;
UPDATE paperboat.session_recordings SET command_sealed = NULL, name_sealed = NULL, key_sealed = NULL
 WHERE command_sealed IS NOT NULL OR name_sealed IS NOT NULL OR key_sealed IS NOT NULL;
DELETE FROM paperboat.team_inbox_manifest_grants;
UPDATE paperboat.team_inbox_requests SET sealed_keys = NULL, writer_public = NULL, expires_at = least(expires_at, now())
 WHERE sealed_keys IS NOT NULL OR stored_metadata IS NOT NULL;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
