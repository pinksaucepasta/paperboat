-- +goose Up
-- Keys that open stored data are post-quantum now (shared/hybridkem): a public key is 1,216 bytes and a sealed 32-byte
-- key 1,168. 1034 removes what the old keys sealed; 1035 validates.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.environment_password_vaults
 DROP CONSTRAINT environment_password_vaults_envelope_check,
 ADD CONSTRAINT environment_password_vaults_envelope_check CHECK (octet_length(envelope) BETWEEN 1 AND 270432) NOT VALID;
ALTER TABLE paperboat.environment_vault_hosts
 DROP CONSTRAINT environment_vault_hosts_host_public_check,
 ADD CONSTRAINT environment_vault_hosts_host_public_check CHECK (octet_length(host_public) = 1216) NOT VALID;
ALTER TABLE paperboat.environment_vault_team_grants
 DROP CONSTRAINT environment_vault_team_grants_recipient_sharing_public_check,
 ADD CONSTRAINT environment_vault_team_grants_recipient_sharing_public_check CHECK (octet_length(recipient_sharing_public) = 1216) NOT VALID,
 DROP CONSTRAINT environment_vault_team_grants_envelope_check,
 ADD CONSTRAINT environment_vault_team_grants_envelope_check CHECK (octet_length(envelope) BETWEEN 1 AND 4816) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
