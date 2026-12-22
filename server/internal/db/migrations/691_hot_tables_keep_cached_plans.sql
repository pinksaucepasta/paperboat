-- +goose Up
-- PostgreSQL discards every cached plan that reads a table when that table is analyzed or vacuumed, in every connection.
-- These tables are small and updated by every heartbeat, so the default thresholds (50 rows + 10 or 20 %) had them
-- analyzed about once a minute each, and the plans of the access and routing functions were made again each time:
-- runtime_carrier_valid takes 7.9 ms with a new plan and 0.2 ms with a kept one. Their rows are read by key and their
-- updates are HOT, so neither the statistics nor the dead rows need that pace.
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
