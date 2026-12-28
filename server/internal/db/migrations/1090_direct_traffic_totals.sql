-- +goose Up
-- Restore hourly direct-traffic totals in traffic_hourly (dropped by 878 when the old dashboard had no reader left),
-- so the admin overview reads Direct bytes without scanning bandwidth_events. Shard by machine_hash%16 (as 811) so
-- concurrent batches from one machine take one shard row in order.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.add_direct_bandwidth() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE up bigint := NEW.upload_bytes; down bigint := NEW.download_bytes;
BEGIN
 IF TG_OP='UPDATE' THEN up := up-OLD.upload_bytes; down := down-OLD.download_bytes; END IF;
 IF up=0 AND down=0 THEN RETURN NULL; END IF;
 INSERT INTO paperboat.traffic_hourly(hour,category,node_id,shard,upload_bytes,download_bytes)
 SELECT date_trunc('hour',NEW.interval_start AT TIME ZONE 'UTC') AT TIME ZONE 'UTC','direct','',abs(NEW.machine_hash%16),up,down
 FROM paperboat.bandwidth_paths WHERE id=NEW.path_id AND mode='direct'
 ON CONFLICT(hour,category,node_id,shard) DO UPDATE SET upload_bytes=traffic_hourly.upload_bytes+EXCLUDED.upload_bytes,download_bytes=traffic_hourly.download_bytes+EXCLUDED.download_bytes;
 RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS bandwidth_direct_traffic_insert ON paperboat.bandwidth_events;
CREATE TRIGGER bandwidth_direct_traffic_insert AFTER INSERT ON paperboat.bandwidth_events FOR EACH ROW
 WHEN (current_setting('paperboat.unpacking',true) IS DISTINCT FROM 'on') EXECUTE FUNCTION paperboat.add_direct_bandwidth();
DROP TRIGGER IF EXISTS bandwidth_direct_traffic_update ON paperboat.bandwidth_events;
CREATE TRIGGER bandwidth_direct_traffic_update AFTER UPDATE OF upload_bytes, download_bytes ON paperboat.bandwidth_events FOR EACH ROW
 WHEN (current_setting('paperboat.unpacking',true) IS DISTINCT FROM 'on' AND (OLD.upload_bytes<>NEW.upload_bytes OR OLD.download_bytes<>NEW.download_bytes)) EXECUTE FUNCTION paperboat.add_direct_bandwidth();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS bandwidth_direct_traffic_update ON paperboat.bandwidth_events;
DROP TRIGGER IF EXISTS bandwidth_direct_traffic_insert ON paperboat.bandwidth_events;
DROP FUNCTION IF EXISTS paperboat.add_direct_bandwidth();
