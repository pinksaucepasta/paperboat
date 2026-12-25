-- +goose Up
-- The totals of direct and relayed traffic had no reader left. The previous server still adds its nodes' bytes to
-- traffic_hourly, so traffic_hourly and traffic_daily are dropped one deploy later.
SET LOCAL lock_timeout = '5s';
DROP TRIGGER bandwidth_direct_traffic_insert ON paperboat.bandwidth_events;
DROP TRIGGER bandwidth_direct_traffic_update ON paperboat.bandwidth_events;
DROP FUNCTION paperboat.add_direct_bandwidth();

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.add_direct_bandwidth() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE up bigint := NEW.upload_bytes; down bigint := NEW.download_bytes;
BEGIN
 IF TG_OP='UPDATE' THEN up := up-OLD.upload_bytes; down := down-OLD.download_bytes; END IF;
 INSERT INTO paperboat.traffic_hourly(hour,category,node_id,shard,upload_bytes,download_bytes)
 SELECT date_trunc('hour',NEW.interval_start AT TIME ZONE 'UTC') AT TIME ZONE 'UTC','direct','',abs(NEW.machine_hash%16),up,down
 FROM paperboat.bandwidth_paths WHERE id=NEW.path_id AND mode='direct'
 ON CONFLICT(hour,category,node_id,shard) DO UPDATE SET upload_bytes=traffic_hourly.upload_bytes+EXCLUDED.upload_bytes,download_bytes=traffic_hourly.download_bytes+EXCLUDED.download_bytes;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER bandwidth_direct_traffic_insert AFTER INSERT ON paperboat.bandwidth_events FOR EACH ROW
 WHEN (current_setting('paperboat.unpacking',true) IS DISTINCT FROM 'on') EXECUTE FUNCTION paperboat.add_direct_bandwidth();
CREATE TRIGGER bandwidth_direct_traffic_update AFTER UPDATE ON paperboat.bandwidth_events FOR EACH ROW
 WHEN (OLD.upload_bytes<>NEW.upload_bytes OR OLD.download_bytes<>NEW.download_bytes) EXECUTE FUNCTION paperboat.add_direct_bandwidth();
