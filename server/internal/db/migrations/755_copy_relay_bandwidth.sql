-- +goose Up
-- The relay reports an earlier server charged and a machine may still send again (delivered up to 7 days late): see 746.
SELECT count(paperboat.record_bandwidth(operation_id,workspace_id,resource_kind,resource_id,resource_name,resource_route_id,machine_id,machine_name,
 mode,hosting,node_id,node_name,upload_bytes,download_bytes,interval_start,interval_end,actor_account_id)::text)
FROM paperboat.resource_bandwidth_events WHERE mode='relay' AND operation_id LIKE 'native:%' AND interval_end>now()-interval '8 days';

-- +goose Down
SELECT 1;
