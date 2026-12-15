-- The issuer epoch (PLAN 3b "Offline-capable authority" point 7). Run once after every database restore, before a
-- server starts (README "Restore"). A restore rolls back the counters that clients hold and compare monotonically:
-- a daemon that saw a later generation refused every new configuration as stale (cli tailnet/authority.go Apply), a
-- relay fenced every new grant, a host refused every new managed-SSH CA set and was woken for no topic change
-- (machineevents changed: sum of topic generations > known), until the restored counter climbed
-- past what they held (NetBird's network serial has the same wedge: ref/netbird/client/internal/engine.go
-- updateNetworkMap "received outdated NetworkMap"). Each such counter is the pair (issuer_epoch, generation) in one
-- integer: the epoch is the high bits, seconds since 2026-01-01 UTC times 2^20 (2^53 is 272 years away). Lifting
-- every counter to the current epoch puts it above anything issued before the restore (a counter moves by far less
-- than 2^20 per second), so clients take the restored state as newer and nothing issued after the restore point is
-- issued again under the same number. Time, not epoch+1, so a second restore to a point before the first still
-- lands above the first. A plain file, not a migration, so it runs on the schema the restore brought back (older than
-- live when the point is before a migration: what came later is skipped).
-- Updating only these columns fires no publishing trigger (peer_policy_update and the topic triggers name others).
DO $$
DECLARE
 base bigint := floor(extract(epoch FROM clock_timestamp() - timestamptz '2026-01-01 00:00:00+00'))::bigint * 1048576;
BEGIN
 -- Peer-network configurations, relay grants and regional candidates all carry this generation.
 UPDATE paperboat.peer_network_identities SET config_generation = GREATEST(config_generation + 1, base);
 UPDATE paperboat.machine_topic_generations SET generation = GREATEST(generation + 1, base);
 -- account_topic_generations is a view: base row + bumps (migration 450), so the base carries the epoch.
 UPDATE paperboat.account_topic_base SET generation = GREATEST(generation + 1, base);
 IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'paperboat'
   AND table_name = 'managed_ssh_ca_fetches' AND column_name = 'set_version') THEN  -- migration 564
  UPDATE paperboat.managed_ssh_ca_fetches SET set_version = GREATEST(set_version + 1, base);
 END IF;
 -- Endpoints registered after the restore point lost their rows; their addresses are not handed to new endpoints.
 PERFORM setval('paperboat.peer_network_virtual_address_seq',
  GREATEST((SELECT last_value FROM paperboat.peer_network_virtual_address_seq), base));
 RAISE NOTICE 'issuer epoch raised to %', base;
END $$;
