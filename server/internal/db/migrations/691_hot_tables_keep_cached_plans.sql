-- +goose Up
-- Analyze or vacuum discards every cached plan reading a table, in every connection, and these small heartbeat tables
-- were analyzed about once a minute. They are read by key and updated HOT, so they need neither pace.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
DO $$
DECLARE hot text;
BEGIN
 FOREACH hot IN ARRAY ARRAY['control_tunnel_nodes','user_machines','runtime_carrier_attachments','peer_network_identities','machine_edge_placements',
  'machine_topic_generations','machine_service_snapshots','lazy_runtime_owners','user_machine_update_observations','cli_client_sessions',
  'billing_workspace_usage_periods'] LOOP
  EXECUTE format('ALTER TABLE paperboat.%I SET (autovacuum_analyze_threshold = 5000, autovacuum_analyze_scale_factor = 1, autovacuum_vacuum_threshold = 2000)', hot);
 END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
