-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Usage is pre-aggregated on write: counter rows per workspace, UTC hour and day of interval_end, resource, machine, path and
-- member (the keys and hour every reader of resource_bandwidth_events groups or filters by, the same shape as the retention
-- rollup). A trigger keeps it current in the transaction that writes each usage report, so GET /v1/usage reads bucket rows
-- instead of every raw event in the window, and the totals are as fresh as the last report.
-- Idempotent with the report dedupe: a replayed report hits the events' operation_id key and its update changes nothing,
-- and a cumulative native report adds only its growth. Rows the retention worker merges into rollup:* rows were counted
-- when written, so rollup rows and the deletes that compact or expire raw rows never touch the buckets.
-- Pre-launch, no backfill: history written before this migration is not in the buckets.
-- Each event is counted twice, once in its UTC hour and once in its UTC day (span), so a 30-day window reads about 30 day
-- rows per key and only its edge days come from hour rows.
CREATE TABLE paperboat.resource_bandwidth_hourly (
 workspace_id text NOT NULL,
 span text NOT NULL CHECK(span IN ('hour','day')),
 bucket_start timestamptz NOT NULL,
 resource_kind text NOT NULL,
 resource_id text NOT NULL,
 resource_route_id text NOT NULL,
 machine_id text NOT NULL,
 mode text NOT NULL,
 hosting text NOT NULL,
 node_id text NOT NULL,
 actor_account_id text NOT NULL,
 resource_name text NOT NULL,
 machine_name text NOT NULL,
 node_name text NOT NULL,
 upload_bytes bigint NOT NULL,
 download_bytes bigint NOT NULL,
 events bigint NOT NULL,
 PRIMARY KEY (workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id)
);
CREATE INDEX resource_bandwidth_hourly_retention ON paperboat.resource_bandwidth_hourly(bucket_start);
-- +goose StatementBegin
CREATE FUNCTION paperboat.add_resource_bandwidth_hourly() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE s text; old_start timestamptz; new_start timestamptz; same_keys boolean := false;
BEGIN
 IF TG_OP = 'UPDATE' THEN
  same_keys := OLD.workspace_id=NEW.workspace_id AND OLD.resource_kind=NEW.resource_kind AND OLD.resource_id=NEW.resource_id
   AND OLD.resource_route_id=NEW.resource_route_id AND OLD.machine_id=NEW.machine_id AND OLD.mode=NEW.mode AND OLD.hosting=NEW.hosting
   AND OLD.node_id=NEW.node_id AND coalesce(OLD.actor_account_id,'')=coalesce(NEW.actor_account_id,'');
 END IF;
 FOREACH s IN ARRAY ARRAY['hour','day'] LOOP
  new_start := date_trunc(s,NEW.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
  IF TG_OP = 'UPDATE' AND OLD.operation_id NOT LIKE 'rollup:%' THEN
   old_start := date_trunc(s,OLD.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
   IF same_keys AND old_start=new_start THEN
    -- Same bucket: add the growth only (a cumulative report; a replay adds nothing).
    IF NEW.upload_bytes=OLD.upload_bytes AND NEW.download_bytes=OLD.download_bytes THEN CONTINUE; END IF;
    UPDATE paperboat.resource_bandwidth_hourly SET upload_bytes=upload_bytes+NEW.upload_bytes-OLD.upload_bytes,
     download_bytes=download_bytes+NEW.download_bytes-OLD.download_bytes
    WHERE workspace_id=NEW.workspace_id AND span=s AND bucket_start=new_start AND resource_kind=NEW.resource_kind AND resource_id=NEW.resource_id
     AND resource_route_id=NEW.resource_route_id AND machine_id=NEW.machine_id AND mode=NEW.mode AND hosting=NEW.hosting
     AND node_id=NEW.node_id AND actor_account_id=coalesce(NEW.actor_account_id,'');
    IF FOUND THEN CONTINUE; END IF;
   ELSE
    -- The event moved (a later interval_end crossed the bucket, or its member became known): take it out of its old bucket.
    UPDATE paperboat.resource_bandwidth_hourly SET upload_bytes=upload_bytes-OLD.upload_bytes,download_bytes=download_bytes-OLD.download_bytes,events=events-1
    WHERE workspace_id=OLD.workspace_id AND span=s AND bucket_start=old_start AND resource_kind=OLD.resource_kind AND resource_id=OLD.resource_id
     AND resource_route_id=OLD.resource_route_id AND machine_id=OLD.machine_id AND mode=OLD.mode AND hosting=OLD.hosting
     AND node_id=OLD.node_id AND actor_account_id=coalesce(OLD.actor_account_id,'');
    DELETE FROM paperboat.resource_bandwidth_hourly
    WHERE workspace_id=OLD.workspace_id AND span=s AND bucket_start=old_start AND resource_kind=OLD.resource_kind AND resource_id=OLD.resource_id
     AND resource_route_id=OLD.resource_route_id AND machine_id=OLD.machine_id AND mode=OLD.mode AND hosting=OLD.hosting
     AND node_id=OLD.node_id AND actor_account_id=coalesce(OLD.actor_account_id,'') AND events<=0;
   END IF;
  END IF;
  IF NEW.operation_id LIKE 'rollup:%' THEN CONTINUE; END IF;
  INSERT INTO paperboat.resource_bandwidth_hourly AS b(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,
   resource_name,machine_name,node_name,upload_bytes,download_bytes,events)
  VALUES(NEW.workspace_id,s,new_start,NEW.resource_kind,NEW.resource_id,NEW.resource_route_id,NEW.machine_id,NEW.mode,NEW.hosting,NEW.node_id,coalesce(NEW.actor_account_id,''),
   NEW.resource_name,NEW.machine_name,NEW.node_name,NEW.upload_bytes,NEW.download_bytes,1)
  ON CONFLICT(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id) DO UPDATE SET
   upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,download_bytes=b.download_bytes+EXCLUDED.download_bytes,events=b.events+1,
   resource_name=greatest(b.resource_name,EXCLUDED.resource_name),machine_name=greatest(b.machine_name,EXCLUDED.machine_name),node_name=greatest(b.node_name,EXCLUDED.node_name);
 END LOOP;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER resource_bandwidth_hourly_insert AFTER INSERT ON paperboat.resource_bandwidth_events
 FOR EACH ROW EXECUTE FUNCTION paperboat.add_resource_bandwidth_hourly();
CREATE TRIGGER resource_bandwidth_hourly_update AFTER UPDATE ON paperboat.resource_bandwidth_events
 FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*) EXECUTE FUNCTION paperboat.add_resource_bandwidth_hourly();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER resource_bandwidth_hourly_update ON paperboat.resource_bandwidth_events;
DROP TRIGGER resource_bandwidth_hourly_insert ON paperboat.resource_bandwidth_events;
DROP FUNCTION paperboat.add_resource_bandwidth_hourly();
DROP TABLE paperboat.resource_bandwidth_hourly;
