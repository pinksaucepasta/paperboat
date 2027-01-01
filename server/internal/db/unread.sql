-- What a migration after the next deploy drops. server/tools/generate.sh applies this on top of the migrations, so no generated query
-- reads a column or table that is about to go. It is deleted together with that migration.
-- That migration first replaces every function whose body names one of these (pg_proc.prosrc): PostgreSQL drops the table
-- without a word and the function fails when called. record_edge_bandwidth (757) is one, and every usage report calls it.
ALTER TABLE tunnel_certificate_records DROP COLUMN IF EXISTS preview_id;
ALTER TABLE tunnel_certificate_records DROP COLUMN IF EXISTS preview_generation;
ALTER TABLE tunnel_certificate_records DROP COLUMN IF EXISTS preview_state;
ALTER TABLE tunnel_certificate_records DROP COLUMN IF EXISTS preview_expires_at;
ALTER TABLE tunnel_log_entries DROP COLUMN IF EXISTS preview_id;
ALTER TABLE lazy_activations DROP COLUMN IF EXISTS preview_id;
ALTER TABLE endpoints DROP COLUMN IF EXISTS preview_lease_id;
ALTER TABLE runtime_carrier_attachments DROP COLUMN IF EXISTS preview_session_id;
ALTER TABLE browser_access_sessions DROP COLUMN IF EXISTS preview_owner_session_id;
ALTER TABLE browser_access_transactions DROP COLUMN IF EXISTS preview_owner_session_id;
ALTER TABLE browser_machine_credentials DROP COLUMN IF EXISTS preview_owner_session_id;
DROP VIEW IF EXISTS preview_routes;
DROP TABLE IF EXISTS preview_handovers;
DROP TABLE IF EXISTS preview_lease_create_operations;
DROP TABLE IF EXISTS preview_domains;
DROP TABLE IF EXISTS preview_leases;
DROP FUNCTION IF EXISTS workspace_private_domain(text);
-- AI agents no longer wait for an approval per call; retention.go empties it within a day until then.
DROP TABLE IF EXISTS mcp_approvals;
