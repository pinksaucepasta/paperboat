-- +goose Up
-- A usage report is needed for eight days (replays, growth, partial hours) but written once: once its hour is over, the reports
-- of one path and hour are kept as one row of arrays instead of one row and four index entries each.
SET LOCAL lock_timeout = '5s';

CREATE TABLE paperboat.bandwidth_packed (
 workspace_hash bigint NOT NULL,
 bucket_start timestamptz NOT NULL,
 path_id uuid NOT NULL,
 machine_hash bigint NOT NULL,
 operations uuid[] NOT NULL,
 uploads bigint[] NOT NULL,
 downloads bigint[] NOT NULL,
 starts timestamptz[] NOT NULL,
 ends timestamptz[] NOT NULL,
 PRIMARY KEY (workspace_hash,bucket_start,path_id)
);
CREATE INDEX bandwidth_packed_machine ON paperboat.bandwidth_packed(machine_hash,bucket_start);
CREATE INDEX bandwidth_packed_retention ON paperboat.bandwidth_packed(bucket_start);

-- Every kept report, packed or not. bucket_start is the UTC hour of interval_end.
CREATE VIEW paperboat.bandwidth_reports AS
SELECT operation,path_id,workspace_hash,machine_hash,upload_bytes,download_bytes,interval_start,interval_end,date_trunc('hour',interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' bucket_start
FROM paperboat.bandwidth_events
UNION ALL
SELECT r.operation,b.path_id,b.workspace_hash,b.machine_hash,r.upload_bytes,r.download_bytes,r.interval_start,r.interval_end,b.bucket_start
FROM paperboat.bandwidth_packed b CROSS JOIN LATERAL unnest(b.operations,b.uploads,b.downloads,b.starts,b.ends) r(operation,upload_bytes,download_bytes,interval_start,interval_end);

-- Packs up to batch machine hours that ended by before, oldest first, and returns one row for each. It takes the lock a
-- machine's own reports take (resourceusage.RecordNative), so none is judged while its earlier copy moves; a busy machine waits
-- for the next pass. An edge's reports need no lock: their receipts already accept each only once.
-- +goose StatementBegin
CREATE FUNCTION paperboat.pack_bandwidth(batch integer,before timestamptz) RETURNS SETOF bigint LANGUAGE plpgsql AS $$
DECLARE m record;
BEGIN
 FOR m IN SELECT p.machine_id,e.machine_hash,date_trunc('hour',e.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS hour
  FROM (SELECT * FROM paperboat.bandwidth_events WHERE interval_end<date_trunc('hour',before AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' ORDER BY interval_end LIMIT batch*60) e
  JOIN paperboat.bandwidth_paths p ON p.id=e.path_id GROUP BY 1,2,3 ORDER BY 3,1 LIMIT batch
 LOOP
  CONTINUE WHEN NOT pg_try_advisory_xact_lock(hashtextextended('native-usage:'||m.machine_id,0));
  WITH gone AS (
   DELETE FROM paperboat.bandwidth_events WHERE machine_hash=m.machine_hash AND interval_end>=m.hour AND interval_end<m.hour+interval '1 hour' RETURNING *
  ) INSERT INTO paperboat.bandwidth_packed AS b(workspace_hash,bucket_start,path_id,machine_hash,operations,uploads,downloads,starts,ends)
  SELECT workspace_hash,m.hour,path_id,machine_hash,array_agg(operation ORDER BY interval_end,operation),array_agg(upload_bytes ORDER BY interval_end,operation),
   array_agg(download_bytes ORDER BY interval_end,operation),array_agg(interval_start ORDER BY interval_end,operation),array_agg(interval_end ORDER BY interval_end,operation)
  FROM gone GROUP BY workspace_hash,path_id,machine_hash
  ON CONFLICT(workspace_hash,bucket_start,path_id) DO UPDATE SET operations=b.operations||EXCLUDED.operations,uploads=b.uploads||EXCLUDED.uploads,
   downloads=b.downloads||EXCLUDED.downloads,starts=b.starts||EXCLUDED.starts,ends=b.ends||EXCLUDED.ends;
  RETURN NEXT m.machine_hash;
 END LOOP;
END $$;
-- +goose StatementEnd

-- Makes a machine's packed reports of these minutes single rows again, before a late or repeated report of the same hours is
-- judged. They are already in the hour, day and traffic sums, so those triggers skip them. The caller holds the machine's lock.
-- A report the replaced server took again during the rollout is a row already (746's forward trigger); that later one stays.
-- +goose StatementBegin
CREATE FUNCTION paperboat.unpack_bandwidth(machine text,minutes timestamptz[]) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
 PERFORM set_config('paperboat.unpacking','on',true); -- not SET on the function: only a superuser may create that
 WITH packed AS (
  DELETE FROM paperboat.bandwidth_packed WHERE machine_hash=hashtextextended(machine,0) AND bucket_start IN (
   SELECT date_trunc('hour',(minute+span) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' FROM unnest(minutes) minute, (VALUES (interval '0'),(interval '1 minute')) v(span))
  RETURNING *
 ) INSERT INTO paperboat.bandwidth_events(operation,path_id,workspace_hash,machine_hash,upload_bytes,download_bytes,interval_start,interval_end)
 SELECT r.operation,b.path_id,b.workspace_hash,b.machine_hash,r.upload_bytes,r.download_bytes,r.interval_start,r.interval_end
 FROM packed b CROSS JOIN LATERAL unnest(b.operations,b.uploads,b.downloads,b.starts,b.ends) r(operation,upload_bytes,download_bytes,interval_start,interval_end)
 ON CONFLICT(operation) DO NOTHING;
 PERFORM set_config('paperboat.unpacking','',true);
END $$;
-- +goose StatementEnd

DROP TRIGGER bandwidth_hourly_insert ON paperboat.bandwidth_events;
CREATE TRIGGER bandwidth_hourly_insert AFTER INSERT ON paperboat.bandwidth_events REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT
 WHEN (current_setting('paperboat.unpacking',true) IS DISTINCT FROM 'on') EXECUTE FUNCTION paperboat.add_bandwidth_hourly();
DROP TRIGGER bandwidth_direct_traffic_insert ON paperboat.bandwidth_events;
CREATE TRIGGER bandwidth_direct_traffic_insert AFTER INSERT ON paperboat.bandwidth_events FOR EACH ROW
 WHEN (current_setting('paperboat.unpacking',true) IS DISTINCT FROM 'on') EXECUTE FUNCTION paperboat.add_direct_bandwidth();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT paperboat.unpack_bandwidth(p.machine_id,ARRAY[b.bucket_start]) FROM paperboat.bandwidth_packed b JOIN paperboat.bandwidth_paths p ON p.id=b.path_id;
DROP TRIGGER bandwidth_hourly_insert ON paperboat.bandwidth_events;
CREATE TRIGGER bandwidth_hourly_insert AFTER INSERT ON paperboat.bandwidth_events
 REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.add_bandwidth_hourly();
DROP TRIGGER bandwidth_direct_traffic_insert ON paperboat.bandwidth_events;
CREATE TRIGGER bandwidth_direct_traffic_insert AFTER INSERT ON paperboat.bandwidth_events FOR EACH ROW EXECUTE FUNCTION paperboat.add_direct_bandwidth();
DROP FUNCTION paperboat.unpack_bandwidth(text,timestamptz[]);
DROP FUNCTION paperboat.pack_bandwidth(integer,timestamptz);
DROP VIEW paperboat.bandwidth_reports;
DROP TABLE paperboat.bandwidth_packed;
