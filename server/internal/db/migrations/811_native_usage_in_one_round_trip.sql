-- +goose Up
-- A computer's usage report took eleven round trips, and each held a database connection while the server waited for its turn on
-- the CPU. What was judged between them is one function now, so a batch of reports is recorded with one message.
SET LOCAL lock_timeout = '5s';

-- Records one report of a machine and returns the bytes it adds to what was recorded of the same stream and minute: a replayed
-- or older report adds nothing. NULL: the machine already has 8192 reports of that minute, and nothing was recorded. The caller
-- holds the machine's lock (resourceusage.RecordNative). enable_seqscan = off as in 131: a session that planned this while the
-- reports were none, as after a quiet hour is packed, read all that came later for each of them.
-- +goose StatementBegin
CREATE FUNCTION paperboat.record_native_bandwidth(p_operation text,p_workspace text,p_kind text,p_resource text,p_resource_name text,p_route text,p_machine text,p_machine_name text,
 p_mode text,p_hosting text,p_node text,p_node_name text,p_upload bigint,p_download bigint,p_start timestamptz,p_end timestamptz,p_actor text)
 RETURNS bigint LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' SET enable_seqscan TO off AS $$
DECLARE up bigint; down bigint; machine bigint := hashtextextended(p_machine,0);
BEGIN
 SELECT upload_bytes,download_bytes INTO up,down FROM paperboat.bandwidth_events WHERE operation=paperboat.bandwidth_key(p_operation);
 IF NOT FOUND THEN
  -- Row comparisons, so only the index on machine and end fits: compared one by one, the planner took the index on the end alone
  -- (the last minute is newer than its statistics, so it expected no rows) and read every machine's reports of that minute. The
  -- machine is named alone too: from the row comparisons the planner expects a ninth of the table, and starts parallel workers.
  IF (SELECT count(*) FROM paperboat.bandwidth_events WHERE machine_hash=machine AND (machine_hash,interval_end)>=(machine,p_start)
   AND (machine_hash,interval_end)<=(machine,p_start+interval '1 minute') AND interval_start=p_start)>=8192 THEN RETURN NULL; END IF;
  up := 0; down := 0;
 END IF;
 PERFORM paperboat.record_bandwidth(p_operation,p_workspace,p_kind,p_resource,p_resource_name,p_route,p_machine,p_machine_name,p_mode,p_hosting,p_node,p_node_name,p_upload,p_download,p_start,p_end,p_actor);
 RETURN greatest(up,p_upload)-up+greatest(down,p_download)-down;
END $$;
-- +goose StatementEnd
ALTER FUNCTION paperboat.record_bandwidth(text,text,text,text,text,text,text,text,text,text,text,text,bigint,bigint,timestamptz,timestamptz,text) SET enable_seqscan TO off;

-- 746's function with the shard chosen by machine, not by report: the reports of one batch touched several shards in any order,
-- so two machines' batches could each wait for a shard the other held. A batch of two hours still takes a row of each; it records
-- its reports oldest first (resourceusage.RecordNative).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.add_direct_bandwidth() RETURNS trigger LANGUAGE plpgsql AS $$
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

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.add_direct_bandwidth() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE up bigint := NEW.upload_bytes; down bigint := NEW.download_bytes;
BEGIN
 IF TG_OP='UPDATE' THEN up := up-OLD.upload_bytes; down := down-OLD.download_bytes; END IF;
 INSERT INTO paperboat.traffic_hourly(hour,category,node_id,shard,upload_bytes,download_bytes)
 SELECT date_trunc('hour',NEW.interval_start AT TIME ZONE 'UTC') AT TIME ZONE 'UTC','direct','',abs(hashtext(NEW.operation::text)%16),up,down
 FROM paperboat.bandwidth_paths WHERE id=NEW.path_id AND mode='direct'
 ON CONFLICT(hour,category,node_id,shard) DO UPDATE SET upload_bytes=traffic_hourly.upload_bytes+EXCLUDED.upload_bytes,download_bytes=traffic_hourly.download_bytes+EXCLUDED.download_bytes;
 RETURN NULL;
END $$;
-- +goose StatementEnd
ALTER FUNCTION paperboat.record_bandwidth(text,text,text,text,text,text,text,text,text,text,text,text,bigint,bigint,timestamptz,timestamptz,text) RESET enable_seqscan;
DROP FUNCTION paperboat.record_native_bandwidth(text,text,text,text,text,text,text,text,text,text,text,text,bigint,bigint,timestamptz,timestamptz,text);
