-- +goose Up
-- The hourly/day usage buckets (536) were filled by a row-level insert trigger: two upserts per event, so a report of N
-- events made 2N upserts, mostly on the same few bucket rows (201,000 events: 402,000 upserts, past the statement
-- timeout under load). Inserts are now added once per statement: the new events grouped by bucket key, one upsert per
-- bucket row, the same sums, counts and names (greatest) as before. Updates stay row level (536): each needs its own
-- old row to move or grow its bucket. Prior art: 193 and 365 (statement triggers over transition tables).
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION paperboat.add_resource_bandwidth_hourly_rows() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO paperboat.resource_bandwidth_hourly AS b(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,
  resource_name,machine_name,node_name,upload_bytes,download_bytes,events)
 SELECT e.workspace_id,s.span,date_trunc(s.span,e.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',e.resource_kind,e.resource_id,e.resource_route_id,e.machine_id,e.mode,e.hosting,e.node_id,coalesce(e.actor_account_id,''),
  max(e.resource_name),max(e.machine_name),max(e.node_name),sum(e.upload_bytes),sum(e.download_bytes),count(*)
 FROM new_rows e CROSS JOIN (VALUES ('hour'),('day')) s(span)
 WHERE e.operation_id NOT LIKE 'rollup:%'
 GROUP BY 1,2,3,4,5,6,7,8,9,10,11
 -- Lock order: hour before day, then by key, as the row-level update trigger takes them (hour, then day, per event);
 -- an unordered aggregate could take a day row first and deadlock with a concurrent replay of the same report.
 ORDER BY 2 DESC,1,3,4,5,6,7,8,9,10,11
 ON CONFLICT(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id) DO UPDATE SET
  upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,download_bytes=b.download_bytes+EXCLUDED.download_bytes,events=b.events+EXCLUDED.events,
  resource_name=greatest(b.resource_name,EXCLUDED.resource_name),machine_name=greatest(b.machine_name,EXCLUDED.machine_name),node_name=greatest(b.node_name,EXCLUDED.node_name);
 RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER resource_bandwidth_hourly_insert ON paperboat.resource_bandwidth_events;
CREATE TRIGGER resource_bandwidth_hourly_insert AFTER INSERT ON paperboat.resource_bandwidth_events
 REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.add_resource_bandwidth_hourly_rows();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER resource_bandwidth_hourly_insert ON paperboat.resource_bandwidth_events;
CREATE TRIGGER resource_bandwidth_hourly_insert AFTER INSERT ON paperboat.resource_bandwidth_events
 FOR EACH ROW EXECUTE FUNCTION paperboat.add_resource_bandwidth_hourly();
DROP FUNCTION paperboat.add_resource_bandwidth_hourly_rows();
