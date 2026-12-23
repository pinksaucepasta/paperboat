-- +goose Up
-- Usage history repeated the same IDs and names in every one-minute row and again in every hour and day row (1,035 and 895
-- bytes a row on live, 2026-12-23). They are kept once per path now: bandwidth_paths holds the text, bandwidth_events (a row
-- per report, for replays, growth and partial hours) and bandwidth_hourly (sums per UTC hour and day) point to it.
-- Charging is not here: it happens where a report is accepted, from the growth of its bandwidth_events row.
-- Pre-launch, no backfill of the history. The old tables stay for the server this release replaces, which still writes them
-- during the rollout; the next release drops them.
SET LOCAL lock_timeout = '5s';

-- A path is one combination of these columns; a renamed machine or resource starts a new one, so old traffic keeps its name.
CREATE TABLE paperboat.bandwidth_paths (
 id uuid PRIMARY KEY,
 last_seen date NOT NULL,
 workspace_id text NOT NULL,
 resource_kind text NOT NULL,
 resource_id text NOT NULL,
 resource_route_id text NOT NULL,
 machine_id text NOT NULL,
 mode text NOT NULL CHECK(mode IN ('direct','relay','edge')),
 hosting text NOT NULL CHECK(hosting IN ('managed','self_hosted','none','unknown')),
 node_id text NOT NULL,
 actor_account_id text NOT NULL,
 resource_name text NOT NULL,
 machine_name text NOT NULL,
 node_name text NOT NULL
);
CREATE INDEX bandwidth_paths_retention ON paperboat.bandwidth_paths(last_seen);
CREATE INDEX bandwidth_paths_workspace ON paperboat.bandwidth_paths(workspace_id);

-- workspace_hash and machine_hash (hashtextextended) only find rows; readers compare the path's own text as well.
CREATE TABLE paperboat.bandwidth_events (
 operation uuid PRIMARY KEY,
 path_id uuid NOT NULL,
 workspace_hash bigint NOT NULL,
 machine_hash bigint NOT NULL,
 upload_bytes bigint NOT NULL CHECK(upload_bytes>=0),
 download_bytes bigint NOT NULL CHECK(download_bytes>=0),
 interval_start timestamptz NOT NULL,
 interval_end timestamptz NOT NULL CHECK(interval_end>=interval_start)
) WITH (autovacuum_vacuum_insert_scale_factor = 0.02, autovacuum_analyze_scale_factor = 0.02, autovacuum_vacuum_scale_factor = 0.05);
CREATE INDEX bandwidth_events_workspace ON paperboat.bandwidth_events(workspace_hash,interval_end);
CREATE INDEX bandwidth_events_machine ON paperboat.bandwidth_events(machine_hash,interval_end);
CREATE INDEX bandwidth_events_retention ON paperboat.bandwidth_events(interval_end);

-- last_end is the latest report end in the bucket: it places a partial hour whose reports are no longer kept.
CREATE TABLE paperboat.bandwidth_hourly (
 workspace_hash bigint NOT NULL,
 bucket_start timestamptz NOT NULL,
 path_id uuid NOT NULL,
 upload_bytes bigint NOT NULL,
 download_bytes bigint NOT NULL,
 last_end timestamptz NOT NULL,
 events integer NOT NULL,
 is_day boolean NOT NULL,
 PRIMARY KEY (workspace_hash,is_day,bucket_start,path_id)
);
CREATE INDEX bandwidth_hourly_retention ON paperboat.bandwidth_hourly(bucket_start);

-- +goose StatementBegin
CREATE FUNCTION paperboat.bandwidth_key(value text) RETURNS uuid LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
 SELECT encode(substr(sha256(convert_to(value,'UTF8')),1,16),'hex')::uuid
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.bandwidth_path_key(workspace text,kind text,resource text,route text,machine text,mode text,hosting text,node text,actor text,resource_name text,machine_name text,node_name text)
 RETURNS uuid LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
 SELECT paperboat.bandwidth_key(array_to_json(ARRAY[workspace,kind,resource,route,machine,mode,hosting,node,actor,resource_name,machine_name,node_name])::text)
$$;
-- +goose StatementEnd

-- The one writer. A report is cumulative per operation: a replay or an older copy changes nothing, a later one raises it, and
-- a member that becomes known moves it to the member's path.
-- +goose StatementBegin
CREATE FUNCTION paperboat.record_bandwidth(p_operation text,p_workspace text,p_kind text,p_resource text,p_resource_name text,p_route text,p_machine text,p_machine_name text,
 p_mode text,p_hosting text,p_node text,p_node_name text,p_upload bigint,p_download bigint,p_start timestamptz,p_end timestamptz,p_actor text)
 RETURNS void LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE path uuid := paperboat.bandwidth_path_key(p_workspace,p_kind,p_resource,p_route,p_machine,p_mode,p_hosting,p_node,coalesce(p_actor,''),p_resource_name,p_machine_name,p_node_name);
BEGIN
 -- Looked up first: ON CONFLICT would lock, and so write, a path that is already there.
 PERFORM 1 FROM paperboat.bandwidth_paths WHERE id=path AND last_seen>=current_date;
 IF NOT FOUND THEN
  -- A late report of a deleted account or team brings nothing back (its paths went with it).
  IF EXISTS(SELECT 1 FROM paperboat.users WHERE p_workspace LIKE 'personal:%' AND id=substr(p_workspace,10) AND status='deleted')
   OR EXISTS(SELECT 1 FROM paperboat.teams WHERE p_workspace LIKE 'team:%' AND team_id=substr(p_workspace,6) AND deleted_at IS NOT NULL) THEN RETURN; END IF;
  INSERT INTO paperboat.bandwidth_paths(id,last_seen,workspace_id,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,resource_name,machine_name,node_name)
  VALUES(path,current_date,p_workspace,p_kind,p_resource,p_route,p_machine,p_mode,p_hosting,p_node,coalesce(p_actor,''),p_resource_name,p_machine_name,p_node_name)
  ON CONFLICT(id) DO UPDATE SET last_seen=EXCLUDED.last_seen;
 END IF;
 INSERT INTO paperboat.bandwidth_events AS e(operation,path_id,workspace_hash,machine_hash,upload_bytes,download_bytes,interval_start,interval_end)
 VALUES(paperboat.bandwidth_key(p_operation),path,hashtextextended(p_workspace,0),hashtextextended(p_machine,0),p_upload,p_download,p_start,p_end)
 ON CONFLICT(operation) DO UPDATE SET
  path_id=CASE WHEN p_actor IS NOT NULL AND EXISTS(SELECT 1 FROM paperboat.bandwidth_paths p WHERE p.id=e.path_id AND p.actor_account_id='' AND p.workspace_id=p_workspace) THEN EXCLUDED.path_id ELSE e.path_id END,
  upload_bytes=greatest(e.upload_bytes,EXCLUDED.upload_bytes),download_bytes=greatest(e.download_bytes,EXCLUDED.download_bytes),interval_end=greatest(e.interval_end,EXCLUDED.interval_end);
END $$;
-- +goose StatementEnd

-- New reports are added to their buckets once per statement, hour before day and then by key, as an update takes them.
-- +goose StatementBegin
CREATE FUNCTION paperboat.add_bandwidth_hourly() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO paperboat.bandwidth_hourly AS b(workspace_hash,is_day,bucket_start,path_id,upload_bytes,download_bytes,last_end,events)
 SELECT e.workspace_hash,s.is_day,date_trunc(s.span,e.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',e.path_id,sum(e.upload_bytes),sum(e.download_bytes),max(e.interval_end),count(*)
 FROM new_rows e CROSS JOIN (VALUES ('hour',false),('day',true)) s(span,is_day)
 GROUP BY 1,2,3,4 ORDER BY 2,1,3,4
 ON CONFLICT(workspace_hash,is_day,bucket_start,path_id) DO UPDATE SET upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,
  download_bytes=b.download_bytes+EXCLUDED.download_bytes,last_end=greatest(b.last_end,EXCLUDED.last_end),events=b.events+EXCLUDED.events;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER bandwidth_hourly_insert AFTER INSERT ON paperboat.bandwidth_events
 REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.add_bandwidth_hourly();

-- A changed report leaves its old bucket and enters the new one, usually the same: only its growth is added.
-- +goose StatementBegin
CREATE FUNCTION paperboat.move_bandwidth_hourly() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE s record; old_start timestamptz; new_start timestamptz; moved boolean;
BEGIN
 FOR s IN SELECT * FROM (VALUES ('hour',false),('day',true)) v(span,is_day) LOOP
  old_start := date_trunc(s.span,OLD.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
  new_start := date_trunc(s.span,NEW.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
  moved := old_start<>new_start OR OLD.path_id<>NEW.path_id;
  IF moved THEN
   UPDATE paperboat.bandwidth_hourly SET upload_bytes=upload_bytes-OLD.upload_bytes,download_bytes=download_bytes-OLD.download_bytes,events=events-1
   WHERE workspace_hash=OLD.workspace_hash AND is_day=s.is_day AND bucket_start=old_start AND path_id=OLD.path_id;
   DELETE FROM paperboat.bandwidth_hourly
   WHERE workspace_hash=OLD.workspace_hash AND is_day=s.is_day AND bucket_start=old_start AND path_id=OLD.path_id AND events<=0;
  END IF;
  INSERT INTO paperboat.bandwidth_hourly AS b(workspace_hash,is_day,bucket_start,path_id,upload_bytes,download_bytes,last_end,events)
  VALUES(NEW.workspace_hash,s.is_day,new_start,NEW.path_id,NEW.upload_bytes-CASE WHEN moved THEN 0 ELSE OLD.upload_bytes END,
   NEW.download_bytes-CASE WHEN moved THEN 0 ELSE OLD.download_bytes END,NEW.interval_end,CASE WHEN moved THEN 1 ELSE 0 END)
  ON CONFLICT(workspace_hash,is_day,bucket_start,path_id) DO UPDATE SET upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,
   download_bytes=b.download_bytes+EXCLUDED.download_bytes,last_end=greatest(b.last_end,EXCLUDED.last_end),events=b.events+EXCLUDED.events;
 END LOOP;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER bandwidth_hourly_update AFTER UPDATE ON paperboat.bandwidth_events
 FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*) EXECUTE FUNCTION paperboat.move_bandwidth_hourly();

-- The operator dashboard's direct traffic (449), for the new rows.
-- +goose StatementBegin
CREATE FUNCTION paperboat.add_direct_bandwidth() RETURNS trigger LANGUAGE plpgsql AS $$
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
CREATE TRIGGER bandwidth_direct_traffic_insert AFTER INSERT ON paperboat.bandwidth_events FOR EACH ROW EXECUTE FUNCTION paperboat.add_direct_bandwidth();
CREATE TRIGGER bandwidth_direct_traffic_update AFTER UPDATE ON paperboat.bandwidth_events FOR EACH ROW
 WHEN (OLD.upload_bytes<>NEW.upload_bytes OR OLD.download_bytes<>NEW.download_bytes) EXECUTE FUNCTION paperboat.add_direct_bandwidth();

-- project_edge_bandwidth (554) with the new writer; which receipt belongs to what is unchanged.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.project_edge_bandwidth(receipt_operation text)
 RETURNS void
 LANGUAGE plpgsql
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 PERFORM paperboat.record_bandwidth('edge:'||r.operation_id,
 coalesce(r.workspace_id,a.workspace_id,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END),
 CASE WHEN p.id IS NOT NULL THEN 'preview' WHEN t.id IS NOT NULL THEN 'tunnel' ELSE 'route' END,
 coalesce(p.id,t.id,r.route_id),coalesce(p.endpoint,t.name,r.route_id),'',coalesce(m.id,''),coalesce(m.alias,''),
 'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
 r.edge_node_id,coalesce(i.name,r.edge_node_id),CASE WHEN r.direction='ingress' THEN r.delta_bytes ELSE 0 END,CASE WHEN r.direction='egress' THEN r.delta_bytes ELSE 0 END,r.interval_start,r.interval_end,coalesce(r.actor_account_id,a.actor_account_id))
 FROM paperboat.control_usage_receipts r
 LEFT JOIN paperboat.usage_accounting_authorities a ON a.authority_id=r.authority_id AND a.edge_node_id=r.edge_node_id AND a.environment_id=r.environment_id AND a.route_id=r.route_id AND a.route_revision=r.route_revision
 LEFT JOIN LATERAL (SELECT e.preview_lease_id AS preview_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='preview' WHERE er.id=r.route_id AND er.revision=r.route_revision LIMIT 1) pa ON true
 LEFT JOIN paperboat.preview_leases p ON p.id=pa.preview_id
 LEFT JOIN paperboat.tunnel_routes tr ON tr.id=r.route_id
 LEFT JOIN paperboat.tunnels t ON t.id=tr.tunnel_id AND p.id IS NULL
 LEFT JOIN paperboat.user_machines m ON m.id=coalesce(p.owner_machine_id,t.created_by_host_id)
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=r.edge_node_id
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=r.edge_node_id
 WHERE r.operation_id=receipt_operation AND r.delta_bytes>0
 AND coalesce(r.workspace_id,a.workspace_id,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END) IS NOT NULL;
END
$function$;
-- +goose StatementEnd

-- A relay report is charged by its growth over the recorded row, so rows the replaced server writes during the rollout must
-- be known here, or a replay is charged twice (755 copies the ones written before). Edge reports are charged by receipt and
-- direct ones not at all.
-- +goose StatementBegin
CREATE FUNCTION paperboat.forward_relay_bandwidth() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.record_bandwidth(NEW.operation_id,NEW.workspace_id,NEW.resource_kind,NEW.resource_id,NEW.resource_name,NEW.resource_route_id,NEW.machine_id,NEW.machine_name,
  NEW.mode,NEW.hosting,NEW.node_id,NEW.node_name,NEW.upload_bytes,NEW.download_bytes,NEW.interval_start,NEW.interval_end,NEW.actor_account_id);
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER resource_bandwidth_forward_relay AFTER INSERT OR UPDATE ON paperboat.resource_bandwidth_events
 FOR EACH ROW WHEN (NEW.mode='relay' AND NEW.operation_id LIKE 'native:%') EXECUTE FUNCTION paperboat.forward_relay_bandwidth();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER resource_bandwidth_forward_relay ON paperboat.resource_bandwidth_events;
DROP FUNCTION paperboat.forward_relay_bandwidth();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.project_edge_bandwidth(receipt_operation text)
 RETURNS void
 LANGUAGE plpgsql
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 INSERT INTO paperboat.resource_bandwidth_events(operation_id,workspace_id,resource_kind,resource_id,resource_name,machine_id,machine_name,mode,hosting,node_id,node_name,upload_bytes,download_bytes,interval_start,interval_end,actor_account_id)
 SELECT 'edge:'||r.operation_id,
 coalesce(r.workspace_id,a.workspace_id,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END),
 CASE WHEN p.id IS NOT NULL THEN 'preview' WHEN t.id IS NOT NULL THEN 'tunnel' ELSE 'route' END,
 coalesce(p.id,t.id,r.route_id),coalesce(p.endpoint,t.name,r.route_id),coalesce(m.id,''),coalesce(m.alias,''),
 'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
 r.edge_node_id,coalesce(i.name,r.edge_node_id),CASE WHEN r.direction='ingress' THEN r.delta_bytes ELSE 0 END,CASE WHEN r.direction='egress' THEN r.delta_bytes ELSE 0 END,r.interval_start,r.interval_end,coalesce(r.actor_account_id,a.actor_account_id)
 FROM paperboat.control_usage_receipts r
 LEFT JOIN paperboat.usage_accounting_authorities a ON a.authority_id=r.authority_id AND a.edge_node_id=r.edge_node_id AND a.environment_id=r.environment_id AND a.route_id=r.route_id AND a.route_revision=r.route_revision
 LEFT JOIN LATERAL (SELECT e.preview_lease_id AS preview_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='preview' WHERE er.id=r.route_id AND er.revision=r.route_revision LIMIT 1) pa ON true
 LEFT JOIN paperboat.preview_leases p ON p.id=pa.preview_id
 LEFT JOIN paperboat.tunnel_routes tr ON tr.id=r.route_id
 LEFT JOIN paperboat.tunnels t ON t.id=tr.tunnel_id AND p.id IS NULL
 LEFT JOIN paperboat.user_machines m ON m.id=coalesce(p.owner_machine_id,t.created_by_host_id)
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=r.edge_node_id
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=r.edge_node_id
 WHERE r.operation_id=receipt_operation AND r.delta_bytes>0
 AND coalesce(r.workspace_id,a.workspace_id,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END) IS NOT NULL
 ON CONFLICT(operation_id) DO NOTHING;
END
$function$;
-- +goose StatementEnd
DROP TABLE paperboat.bandwidth_hourly;
DROP TABLE paperboat.bandwidth_events;
DROP TABLE paperboat.bandwidth_paths;
DROP FUNCTION paperboat.add_direct_bandwidth();
DROP FUNCTION paperboat.move_bandwidth_hourly();
DROP FUNCTION paperboat.add_bandwidth_hourly();
DROP FUNCTION paperboat.record_bandwidth(text,text,text,text,text,text,text,text,text,text,text,text,bigint,bigint,timestamptz,timestamptz,text);
DROP FUNCTION paperboat.bandwidth_path_key(text,text,text,text,text,text,text,text,text,text,text,text);
DROP FUNCTION paperboat.bandwidth_key(text);
