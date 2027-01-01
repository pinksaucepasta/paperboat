-- The issuer epoch, run after every restore before a server starts. A restore rolls back counters that
-- clients hold and compare monotonically, so they would refuse everything new until the counter caught up.
-- Each such counter is (issuer_epoch, generation) in one integer: the epoch is the high bits, seconds
-- since 2026-01-01 UTC times 2^20. Lifting every counter to the current epoch puts it above anything issued
-- before the restore. Time, not epoch+1, so a second restore to an earlier point still lands higher.
-- Plain SQL, not a migration, so it runs on the restored schema, and it fires no publishing trigger.
-- TestRestoreRaisesIssuerEpochOnPostgres runs this file.
DO $$
DECLARE
 base bigint := floor(extract(epoch FROM clock_timestamp() - timestamptz '2026-01-01 00:00:00+00'))::bigint * 1048576;
BEGIN
 -- Peer-network configurations, relay grants and regional candidates all carry this generation.
 UPDATE paperboat.peer_network_identities SET config_generation = GREATEST(config_generation + 1, base);
 UPDATE paperboat.machine_topic_generations SET generation = GREATEST(generation + 1, base);
 -- account_topic_generations is a view over base row and bumps, so the base carries the epoch.
 UPDATE paperboat.account_topic_base SET generation = GREATEST(generation + 1, base);
 IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'paperboat'
   AND table_name = 'managed_ssh_ca_fetches' AND column_name = 'set_version') THEN
  UPDATE paperboat.managed_ssh_ca_fetches SET set_version = GREATEST(set_version + 1, base);
 END IF;
 -- Endpoints registered after the restore point lost their rows; their addresses are not handed to new endpoints.
 PERFORM setval('paperboat.peer_network_virtual_address_seq',
  GREATEST((SELECT last_value FROM paperboat.peer_network_virtual_address_seq), base));
 RAISE NOTICE 'issuer epoch raised to %', base;
END $$;
