-- +goose Up
-- A public port number is claimed once per pool of edges that can meet: a region of Paperboat's edges (its id), or
-- '<scope kind>:<scope id>:<region>', one region of the self-hosted edges an account or team owns. A tunnel claims its number in
-- its entry region alone: no other edge listens for it. On own edges that is the region of every owner whose servers the
-- workspace uses there (a team's servers also serve its members' personal workspaces). A released number stays with its last owner for a day: clients and resolvers keep old addresses far
-- longer than a DNS answer lives.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
-- No foreign key: the hold outlives the tunnel's row. Deleting a tunnel deletes its routes, whose trigger releases.
ALTER TABLE paperboat.tunnel_public_ports ADD COLUMN pool text NOT NULL DEFAULT '', ADD COLUMN owner text NOT NULL DEFAULT '',
 ADD COLUMN released_at timestamptz, DROP CONSTRAINT tunnel_public_ports_tunnel_id_fkey;
ALTER TABLE paperboat.tunnel_public_ports ALTER COLUMN pool DROP DEFAULT, ALTER COLUMN owner DROP DEFAULT,
 DROP CONSTRAINT tunnel_public_ports_pkey, ADD PRIMARY KEY (port, pool);

-- +goose StatementBegin
CREATE FUNCTION paperboat.public_port_hold_v1() RETURNS interval LANGUAGE sql IMMUTABLE AS $$ SELECT interval '24 hours' $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The regions of its own edges a workspace's TCP and UDP tunnels can come in on, its primary region first (rank 1); none on
-- Paperboat's edges.
CREATE FUNCTION paperboat.own_tunnel_regions_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, name text, online boolean, rank bigint)
LANGUAGE sql STABLE AS $$
 SELECT r.id,r.name,r.online,row_number() OVER (ORDER BY array_position(s.regions,r.id) NULLS LAST,r.id)
 FROM (SELECT n.region AS id,coalesce(min(named.display_name),n.region) AS name,
   bool_or(n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds') IS TRUE AS online
  FROM paperboat.selfhost_pool_policies p
  JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
   -- a team's servers serve a person's workspace only while they are in the team
   AND (p.scope_kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,p.scope_id))
  JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.region IS NOT NULL
  LEFT JOIN paperboat.selfhost_regions named ON named.scope_kind=i.scope_kind AND named.scope_id=i.scope_id AND named.slug=n.region
  WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id GROUP BY n.region) r
 LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND s.mode='self-hosted-only'
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The region a workspace's new TCP or UDP tunnel comes in on when nobody names one: its primary region, or the next one while no
-- edge of that serves. NULL when there is none.
CREATE FUNCTION paperboat.default_tunnel_region_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, own boolean) LANGUAGE plpgsql STABLE AS $$
BEGIN
 own := EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p WHERE p.capability='tunnel' AND p.mode='self-hosted-only'
  AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id);
 IF own THEN
  SELECT r.id INTO id FROM paperboat.own_tunnel_regions_v1(wanted_kind,wanted_id) r ORDER BY r.online DESC,r.rank LIMIT 1;
 ELSE
  SELECT o.id INTO id FROM paperboat.operator_regions o
   LEFT JOIN paperboat.workspace_edge_sets s ON s.mode='managed-only' AND s.scope_kind=wanted_kind AND s.scope_id=wanted_id
   ORDER BY o.enabled DESC,
    EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.control_tunnel_nodes n ON n.id=m.node_id
     WHERE m.region_id=o.id AND m.retired_at IS NULL AND n.roles @> ARRAY['edge']::text[] AND n.state='ready' AND n.ready
      AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.public_ingress_verified_at IS NOT NULL) DESC,
    array_position(s.regions,o.id) NULLS LAST,o.id LIMIT 1;
 END IF;
 RETURN NEXT;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The pools a tunnel's numbers are claimed in, in lock order, and on the first call its entry region, which it keeps: its
-- workspace's default (default_tunnel_region_v1). A workspace that changes between Paperboat's edges
-- and its own, or gives up the region of its own, gets a new one. Pool '-' while there is no region at all.
CREATE FUNCTION paperboat.tunnel_port_pools_v1(wanted_tunnel text) RETURNS text[] LANGUAGE plpgsql AS $$
DECLARE
 wanted record;
 policy record;
 own boolean;
 chosen text;
 moved boolean;
 pools text[];
BEGIN
 SELECT t.entry_region,CASE WHEN t.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(t.owner_team_id,t.account_id) AS id
  INTO wanted FROM paperboat.tunnels t WHERE t.id=wanted_tunnel;
 -- Share-locked: a change of the workspace's edges waits for the claims made under the old answer (and then sees them), or
 -- is waited for.
 SELECT mode,installation_ids INTO policy FROM paperboat.selfhost_pool_policies
  WHERE capability='tunnel' AND scope_kind=wanted.kind AND scope_id=wanted.id FOR SHARE;
 own := FOUND AND policy.mode='self-hosted-only';
 IF own THEN
  SELECT r.id INTO chosen FROM paperboat.own_tunnel_regions_v1(wanted.kind,wanted.id) r WHERE r.id=wanted.entry_region;
 ELSE
  SELECT o.id INTO chosen FROM paperboat.operator_regions o WHERE o.id=wanted.entry_region;
 END IF;
 IF chosen IS NULL THEN
  SELECT d.id INTO chosen FROM paperboat.default_tunnel_region_v1(wanted.kind,wanted.id) d;
 END IF;
 moved := chosen IS DISTINCT FROM wanted.entry_region;
 IF moved THEN
  UPDATE paperboat.tunnels SET entry_region=chosen WHERE id=wanted_tunnel;
 END IF;
 IF NOT own THEN
  pools := ARRAY[coalesce(chosen,'-')];
 ELSE
  pools := ARRAY(SELECT wanted.kind||':'||wanted.id||':'||coalesce(chosen,'') UNION SELECT i.scope_kind||':'||i.scope_id||':'||n.region
  FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  WHERE i.id=ANY(policy.installation_ids) AND i.scope_kind<>'global' AND n.region=chosen ORDER BY 1); -- also those of a team they left: they may come back
 END IF;
 IF moved THEN
  PERFORM paperboat.move_public_ports_v1(wanted_tunnel,wanted.kind||':'||wanted.id,pools); -- all its numbers go with it, or none
 END IF;
 RETURN pools;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The name of a region in tunnel addresses: its id on Paperboat's edges. Two owners may call their own regions the same, so
-- those carry a mark of the workspace, in a shape no tunnel name may have (tunnel_region_label_reserved_v1).
CREATE FUNCTION paperboat.tunnel_region_label_v1(wanted_kind text, wanted_id text, region text, own boolean) RETURNS text LANGUAGE sql IMMUTABLE AS $$
SELECT CASE WHEN own THEN 'own-'||left(replace(region,'_','-'),50)||'-'||left(md5(wanted_kind||':'||wanted_id||':'||region),8) ELSE replace(region,'_','-') END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Whether label names a region: it is the host of the region's TCP and UDP tunnels, so no tunnel or preview may have it.
CREATE FUNCTION paperboat.tunnel_region_label_reserved_v1(label text) RETURNS boolean LANGUAGE sql STABLE AS $$
SELECT label ~ '^own-.*-[0-9a-f]{8}$' OR EXISTS (SELECT 1 FROM paperboat.operator_regions WHERE replace(id,'_','-')=label)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.refuse_region_label_v1() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 -- Against operator_region_label_v1: of a name and a region made at the same moment, the second sees the first.
 PERFORM pg_advisory_xact_lock_shared(hashtextextended('tunnel-region-label',0));
 IF paperboat.tunnel_region_label_reserved_v1(split_part(NEW.hostname,'.',1)) THEN
  RAISE EXCEPTION 'managed hostname is the name of a region' USING ERRCODE='23505',CONSTRAINT='managed_hostname_reserved';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER managed_hostname_region_label BEFORE INSERT OR UPDATE OF hostname ON paperboat.managed_hostnames FOR EACH ROW
 WHEN (NEW.resource_kind IN ('tunnel','preview')) EXECUTE FUNCTION paperboat.refuse_region_label_v1();
CREATE TRIGGER tunnel_address_hold_region_label BEFORE INSERT ON paperboat.tunnel_address_holds FOR EACH ROW
 WHEN (NEW.kind='incoming') EXECUTE FUNCTION paperboat.refuse_region_label_v1();

-- +goose StatementBegin
-- The other direction: a new region cannot have the name of a tunnel or preview (deleted ones keep theirs), nor differ from
-- another region only in '_' for '-'.
CREATE FUNCTION paperboat.operator_region_label_v1() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 wanted text := replace(NEW.id,'_','-');
BEGIN
 IF EXISTS (SELECT 1 FROM paperboat.operator_regions WHERE id=NEW.id) THEN
  RETURN NEW; -- the enrolment's upsert of a region that exists
 END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('tunnel-region-label',0));
 IF wanted='domains' -- where every custom domain points (workspacedomain.RoutingLabel)
  OR paperboat.tunnel_region_label_reserved_v1(wanted)
  OR EXISTS (SELECT 1 FROM paperboat.managed_hostnames WHERE split_part(hostname,'.',1)=wanted AND resource_kind IN ('tunnel','preview'))
  OR EXISTS (SELECT 1 FROM paperboat.tunnel_address_holds WHERE split_part(hostname,'.',1)=wanted) THEN
  RAISE EXCEPTION 'the region name % is taken by a tunnel or another region', wanted USING ERRCODE='23505',CONSTRAINT='operator_regions_label';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER operator_region_label BEFORE INSERT ON paperboat.operator_regions FOR EACH ROW EXECUTE FUNCTION paperboat.operator_region_label_v1();

-- +goose StatementBegin
-- What a tunnel's address and status say about its entry region: its name in the address, the name people know it by, and
-- whether an edge of it serves. No row for a tunnel without TCP or UDP ports.
CREATE FUNCTION paperboat.tunnel_entry_v1(wanted_tunnel text) RETURNS TABLE(id text, label text, name text, online boolean) LANGUAGE sql STABLE AS $$
 SELECT t.region,paperboat.tunnel_region_label_v1(t.kind,t.id,t.region,t.own),
  CASE WHEN t.own THEN coalesce((SELECT r.name FROM paperboat.own_tunnel_regions_v1(t.kind,t.id) r WHERE r.id=t.region),t.region)
   ELSE coalesce((SELECT o.display_name FROM paperboat.operator_regions o WHERE o.id=t.region),t.region) END,
  EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.region=t.region AND n.roles @> ARRAY['edge']::text[]
   AND n.state IN ('ready','draining') AND n.last_heartbeat_at>now()-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>now())
   AND CASE WHEN t.own THEN EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids)
      WHERE p.capability='tunnel' AND p.scope_kind=t.kind AND p.scope_id=t.id AND i.node_id=n.id AND i.state='active'
       AND (t.kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,t.id)))
     ELSE EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.operator_regions o ON o.id=m.region_id AND o.enabled
      WHERE m.node_id=n.id AND m.retired_at IS NULL) END)
 FROM (SELECT x.entry_region AS region,s.kind,s.id,EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p
   WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=s.kind AND p.scope_id=s.id) AS own
  FROM paperboat.tunnels x CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(x.owner_team_id,x.account_id) AS id) s
  WHERE x.id=wanted_tunnel AND x.entry_region IS NOT NULL AND EXISTS (SELECT 1 FROM paperboat.tunnel_routes r
   WHERE r.tunnel_id=x.id AND r.protocol IN ('tcp','udp') AND (r.deleted_at IS NULL OR x.desired_state='deleted'))) t
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The host of a tunnel's public TCP and UDP ports, <region>.<base>: shared by the region's tunnels, which their numbers tell apart.
CREATE FUNCTION paperboat.tunnel_region_host_v1(wanted_tunnel text) RETURNS text LANGUAGE sql STABLE AS $$
 SELECT e.label||substring(t.stable_endpoint from position('.' in t.stable_endpoint))
 FROM paperboat.tunnels t CROSS JOIN LATERAL paperboat.tunnel_entry_v1(t.id) e WHERE t.id=wanted_tunnel
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Claims one number for one tunnel in every pool; false when another tunnel has it in one of them (the caller then fails
-- the transaction). A released number goes back to its last owner at once, to anyone else after the hold.
CREATE FUNCTION paperboat.claim_public_port_v1(wanted_port integer, wanted_tunnel text, wanted_owner text, pools text[]) RETURNS boolean LANGUAGE plpgsql AS $$
DECLARE
 refused boolean;
BEGIN
 -- The update takes the row's lock, so a release of the other protocol at the same time waits or is waited for.
 WITH claimed AS (
  INSERT INTO paperboat.tunnel_public_ports AS claim(port,tunnel_id,owner,pool)
  SELECT wanted_port,wanted_tunnel,wanted_owner,p.name FROM unnest(pools) p(name) ORDER BY p.name
  ON CONFLICT (port,pool) DO UPDATE SET (tunnel_id,owner,released_at) = (
   SELECT CASE WHEN takes THEN EXCLUDED.tunnel_id ELSE claim.tunnel_id END, CASE WHEN takes THEN EXCLUDED.owner ELSE claim.owner END,
    CASE WHEN takes THEN NULL ELSE claim.released_at END
   FROM (SELECT claim.tunnel_id=EXCLUDED.tunnel_id OR (claim.released_at IS NOT NULL
    AND (claim.owner=EXCLUDED.owner OR claim.released_at<=now()-paperboat.public_port_hold_v1())) AS takes) rule)
  RETURNING claim.tunnel_id,claim.released_at)
 SELECT EXISTS(SELECT 1 FROM claimed WHERE claimed.tunnel_id<>wanted_tunnel OR claimed.released_at IS NOT NULL) INTO refused;
 RETURN NOT refused;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The number a tunnel's next public route gets: the one its service listens on (origin, host:port) when that is free in the
-- tunnel's own pools; else the lowest nobody holds in any pool, so that a workspace can change its edges without a clash; once
-- every number is held somewhere, the lowest free in the tunnel's own pools. NULL when there is none.
CREATE FUNCTION paperboat.free_public_port_v1(wanted_tunnel text, lowest integer, highest integer, origin text) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
 scope record;
 pools text[];
 found_port integer;
 preferred integer := substring(origin from ':([0-9]{1,5})$')::integer;
 named boolean;
BEGIN
 SELECT CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(owner_team_id,account_id) AS id
  INTO scope FROM paperboat.tunnels WHERE id=wanted_tunnel;
 pools := paperboat.tunnel_port_pools_v1(wanted_tunnel);
 IF preferred BETWEEN lowest AND highest THEN
  -- Until DNS has the region's name, the wildcard above it answers with other regions' edges: then the number must be nobody's.
  SELECT EXISTS (SELECT 1 FROM paperboat.tunnels t JOIN paperboat.edge_dns_publications d
   ON d.owner_id='tunnel_region:'||paperboat.tunnel_region_label_v1(scope.kind,scope.id,t.entry_region,position(':' in pools[1])>0)
   WHERE t.id=wanted_tunnel AND d.state='verified' AND d.desired_addresses<>'[]'::jsonb) INTO named;
  IF NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=preferred AND (p.pool=ANY(pools) OR NOT named)
   AND (p.released_at IS NULL OR (p.owner<>scope.kind||':'||scope.id AND p.released_at>now()-paperboat.public_port_hold_v1()))) THEN
   RETURN preferred;
  END IF;
 END IF;
 SELECT n INTO found_port FROM generate_series(lowest,highest) n
  WHERE NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=n
   AND (p.released_at IS NULL OR (p.owner<>scope.kind||':'||scope.id AND p.released_at>now()-paperboat.public_port_hold_v1()))) ORDER BY n LIMIT 1;
 IF found_port IS NULL THEN
  SELECT n INTO found_port FROM generate_series(lowest,highest) n
   WHERE NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=n AND p.pool=ANY(pools)
    AND (p.released_at IS NULL OR (p.owner<>scope.kind||':'||scope.id AND p.released_at>now()-paperboat.public_port_hold_v1()))) ORDER BY n LIMIT 1;
 END IF;
 RETURN found_port;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_public_port_claim_v1() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 scope record;
BEGIN
 IF TG_OP <> 'DELETE' AND NEW.protocol IN ('tcp','udp') AND NEW.desired_state <> 'deleted' THEN
  SELECT CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(owner_team_id,account_id) AS id
   INTO scope FROM paperboat.tunnels WHERE id=NEW.tunnel_id;
  IF NOT paperboat.claim_public_port_v1(NEW.public_tcp_port,NEW.tunnel_id,scope.kind||':'||scope.id,
   paperboat.tunnel_port_pools_v1(NEW.tunnel_id)) THEN
   RAISE EXCEPTION 'Public port % is already used by another tunnel. Delete this TCP or UDP route and add it again to get a new port.', NEW.public_tcp_port
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
 END IF;
 IF TG_OP <> 'INSERT' AND OLD.protocol IN ('tcp','udp') AND OLD.desired_state <> 'deleted' THEN
  -- Two statements: the second one's snapshot is taken after the lock, so it sees a route committed meanwhile.
  PERFORM 1 FROM paperboat.tunnel_public_ports WHERE port=OLD.public_tcp_port AND tunnel_id=OLD.tunnel_id ORDER BY pool FOR UPDATE;
  UPDATE paperboat.tunnel_public_ports claim SET released_at=now() WHERE claim.port=OLD.public_tcp_port AND claim.tunnel_id=OLD.tunnel_id
   AND claim.released_at IS NULL AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=OLD.tunnel_id
    AND r.public_tcp_port=OLD.public_tcp_port AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Claims every number of a tunnel in pools and releases it (with the hold) everywhere else; refuses when another tunnel has one of
-- them there.
CREATE FUNCTION paperboat.move_public_ports_v1(wanted_tunnel text, wanted_owner text, pools text[]) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 held record;
BEGIN
 FOR held IN SELECT DISTINCT r.public_tcp_port AS port,t.name FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
  WHERE r.tunnel_id=wanted_tunnel AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted' ORDER BY 1 LOOP
  IF NOT paperboat.claim_public_port_v1(held.port,wanted_tunnel,wanted_owner,pools) THEN
   -- Shown to the user as it is (selfhost.portTaken, tunnelv1.translate).
   RAISE EXCEPTION 'Public port % of tunnel "%" is already used by another tunnel in the region it has to move to. Delete that TCP or UDP route or the tunnel, make this change, then add it again to get a new port.', held.port, held.name
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
 END LOOP;
 UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE tunnel_id=wanted_tunnel AND released_at IS NULL AND pool<>ALL(pools);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Does it for every tunnel of a workspace, in the pools it now uses.
CREATE FUNCTION paperboat.reclaim_public_ports_v1(wanted_kind text, wanted_id text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 mine text;
BEGIN
 FOR mine IN SELECT t.id FROM paperboat.tunnels t WHERE ((wanted_kind='team' AND t.owner_team_id=wanted_id)
   OR (wanted_kind='account' AND t.account_id=wanted_id AND t.owner_team_id IS NULL))
  AND EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=t.id AND c.released_at IS NULL) ORDER BY t.id LOOP
  PERFORM paperboat.move_public_ports_v1(mine,wanted_kind||':'||wanted_id,paperboat.tunnel_port_pools_v1(mine));
 END LOOP;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.selfhost_policy_public_ports_v1() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  PERFORM paperboat.reclaim_public_ports_v1(OLD.scope_kind,OLD.scope_id);
 ELSE
  PERFORM paperboat.reclaim_public_ports_v1(NEW.scope_kind,NEW.scope_id);
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
-- Deferred to the commit: the workspace's regions are stored after the policy (selfhost storePair), and name the primary one.
CREATE CONSTRAINT TRIGGER selfhost_policy_public_ports AFTER INSERT OR DELETE OR UPDATE OF mode,installation_ids
ON paperboat.selfhost_pool_policies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION paperboat.selfhost_policy_public_ports_v1();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
