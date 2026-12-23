-- +goose Up
-- A TCP or UDP tunnel with a name on its owner's domain is reached through the domain's wildcard record, which names the edges of
-- every region, so its number is claimed, and listened on, in all of them. Without such a name it stays in its entry region alone; on
-- own edges that address is <region>.<the workspace's domain> while DNS has the region's record there (tunnel_region_host_v1).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_domains and tunnel_routes triggers lock shared 443 names
-- The workspace domain whose name for the entry region was in DNS when the tunnel came in there, and so is in its address; NULL for
-- Paperboat's name.
ALTER TABLE paperboat.tunnels ADD COLUMN entry_domain_id text;

-- +goose StatementBegin
-- Whether a tunnel's numbers are its own in every region instead of its entry region alone.
CREATE FUNCTION paperboat.tunnel_every_region_v1(wanted_tunnel text) RETURNS boolean LANGUAGE sql STABLE AS $$
SELECT EXISTS (SELECT 1 FROM paperboat.tunnel_domains d WHERE d.tunnel_id=wanted_tunnel AND d.port_only AND d.deleted_at IS NULL)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The region whose edges listen on a tunnel's numbers, '*' for every one (nodemesh.EveryEntry); NULL while it has none.
CREATE FUNCTION paperboat.tunnel_listen_region_v1(wanted_tunnel text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT CASE WHEN t.entry_region IS NOT NULL AND paperboat.tunnel_every_region_v1(t.id) THEN '*' ELSE t.entry_region END
FROM paperboat.tunnels t WHERE t.id=wanted_tunnel
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- 772's function, for every region when every_region: Paperboat's, or all of the workspace's own.
CREATE FUNCTION paperboat.tunnel_port_pools_v1(wanted_tunnel text, every_region boolean) RETURNS text[] LANGUAGE plpgsql AS $$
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
 IF own THEN
  pools := ARRAY(SELECT wanted.kind||':'||wanted.id||':'||coalesce(chosen,'')
   UNION SELECT wanted.kind||':'||wanted.id||':'||r.id FROM paperboat.own_tunnel_regions_v1(wanted.kind,wanted.id) r WHERE every_region
   UNION SELECT i.scope_kind||':'||i.scope_id||':'||n.region
  FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  WHERE i.id=ANY(policy.installation_ids) AND i.scope_kind<>'global' AND (n.region=chosen OR every_region AND n.region IS NOT NULL) ORDER BY 1); -- also those of a team they left: they may come back
 ELSIF every_region AND chosen IS NOT NULL THEN
  -- Against operator_region_public_ports_v1, which updates this row: a region made at the same moment waits and gets the claim, or is
  -- waited for and then seen; a serializable claim whose snapshot is older than the region fails here (40001) and is replayed.
  PERFORM 1 FROM paperboat.operator_regions o WHERE o.id=chosen FOR SHARE;
  pools := ARRAY(SELECT o.id FROM paperboat.operator_regions o ORDER BY 1);
 ELSE
  pools := ARRAY[coalesce(chosen,'-')];
 END IF;
 IF moved THEN
  PERFORM paperboat.move_public_ports_v1(wanted_tunnel,wanted.kind||':'||wanted.id,pools); -- all its numbers go with it, or none
 END IF;
 RETURN pools;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_port_pools_v1(wanted_tunnel text) RETURNS text[] LANGUAGE sql AS $$
SELECT paperboat.tunnel_port_pools_v1(wanted_tunnel,paperboat.tunnel_every_region_v1(wanted_tunnel))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- 772's function; every_region asks for a number that is free in every region, for a tunnel that gets a name on its owner's domain next.
CREATE FUNCTION paperboat.free_public_port_v1(wanted_tunnel text, lowest integer, highest integer, origin text, every_region boolean) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
 scope record;
 pools text[];
 found_port integer;
 preferred integer := substring(origin from ':([0-9]{1,5})$')::integer;
 named boolean;
BEGIN
 SELECT CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(owner_team_id,account_id) AS id
  INTO scope FROM paperboat.tunnels WHERE id=wanted_tunnel;
 pools := paperboat.tunnel_port_pools_v1(wanted_tunnel,every_region OR paperboat.tunnel_every_region_v1(wanted_tunnel));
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
CREATE OR REPLACE FUNCTION paperboat.free_public_port_v1(wanted_tunnel text, lowest integer, highest integer, origin text) RETURNS integer LANGUAGE sql AS $$
SELECT paperboat.free_public_port_v1(wanted_tunnel,lowest,highest,origin,false)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.move_public_ports_v1(wanted_tunnel text, wanted_owner text, pools text[]) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 held record;
BEGIN
 FOR held IN SELECT DISTINCT r.public_tcp_port AS port,t.name FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
  WHERE r.tunnel_id=wanted_tunnel AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted' ORDER BY 1 LOOP
  IF NOT paperboat.claim_public_port_v1(held.port,wanted_tunnel,wanted_owner,pools) THEN
   -- Shown to the user as it is (selfhost.portTaken, tunnelv1.translate).
   RAISE EXCEPTION 'Public port % of tunnel "%" is already used by another tunnel in a region it has to be in. Delete that TCP or UDP route or the tunnel, make this change, then add it again to get a new port.', held.port, held.name
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
 END LOOP;
 UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE tunnel_id=wanted_tunnel AND released_at IS NULL AND pool<>ALL(pools);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A name on the owner's domain takes the tunnel's numbers in every region, or is refused; without the last one the other regions'
-- are given back (held for their owner a day).
CREATE FUNCTION paperboat.tunnel_domain_public_ports_v1() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 scope record;
 pools text[];
 held integer;
BEGIN
 SELECT t.id,CASE WHEN t.owner_team_id IS NULL THEN 'account:'||t.account_id ELSE 'team:'||t.owner_team_id END AS owner INTO scope FROM paperboat.tunnels t
  WHERE t.id=coalesce(NEW.tunnel_id,OLD.tunnel_id) AND EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=t.id AND c.released_at IS NULL);
 IF NOT FOUND THEN
  RETURN NULL;
 END IF;
 pools := paperboat.tunnel_port_pools_v1(scope.id);
 FOR held IN SELECT DISTINCT r.public_tcp_port FROM paperboat.tunnel_routes r
  WHERE r.tunnel_id=scope.id AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted' ORDER BY 1 LOOP
  IF NOT paperboat.claim_public_port_v1(held,scope.id,scope.owner,pools) THEN
   -- Shown to the user as it is (tunnelv1.translate).
   RAISE EXCEPTION 'Port % is taken by another tunnel in another region, and a name on your own domain needs the port in every region. Create a new tunnel with this name: it gets a port that is free everywhere.', held
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_every_region';
  END IF;
 END LOOP;
 UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE tunnel_id=scope.id AND released_at IS NULL AND pool<>ALL(pools);
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnel_domain_public_ports AFTER INSERT ON paperboat.tunnel_domains FOR EACH ROW
 WHEN (NEW.port_only AND NEW.deleted_at IS NULL) EXECUTE FUNCTION paperboat.tunnel_domain_public_ports_v1();
CREATE TRIGGER tunnel_domain_public_ports_change AFTER UPDATE OF deleted_at,port_only ON paperboat.tunnel_domains FOR EACH ROW
 WHEN ((NEW.port_only AND NEW.deleted_at IS NULL) IS DISTINCT FROM (OLD.port_only AND OLD.deleted_at IS NULL)) EXECUTE FUNCTION paperboat.tunnel_domain_public_ports_v1();
CREATE TRIGGER tunnel_domain_public_ports_end AFTER DELETE ON paperboat.tunnel_domains FOR EACH ROW
 WHEN (OLD.port_only AND OLD.deleted_at IS NULL) EXECUTE FUNCTION paperboat.tunnel_domain_public_ports_v1();

-- +goose StatementBegin
-- A new region of Paperboat's has every number that is claimed everywhere from its start. Nobody can have one there yet; a number
-- still held from an earlier region of this name goes to the tunnel that serves it elsewhere. A deleted region's claims go with it.
CREATE FUNCTION paperboat.operator_region_public_ports_v1() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  DELETE FROM paperboat.tunnel_public_ports WHERE pool=OLD.id AND released_at IS NULL;
  RETURN NULL;
 END IF;
 UPDATE paperboat.operator_regions SET revision=revision WHERE id<>NEW.id; -- waits for, or fails, the claims made now (tunnel_port_pools_v1)
 INSERT INTO paperboat.tunnel_public_ports(port,pool,tunnel_id,owner)
  SELECT DISTINCT c.port,NEW.id,c.tunnel_id,c.owner FROM paperboat.tunnel_domains d JOIN paperboat.tunnel_public_ports c ON c.tunnel_id=d.tunnel_id
  WHERE d.port_only AND d.deleted_at IS NULL AND c.released_at IS NULL AND c.pool NOT LIKE '%:%'
 ON CONFLICT (port,pool) DO UPDATE SET tunnel_id=EXCLUDED.tunnel_id,owner=EXCLUDED.owner,released_at=NULL WHERE tunnel_public_ports.released_at IS NOT NULL;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER operator_region_public_ports AFTER INSERT OR DELETE ON paperboat.operator_regions FOR EACH ROW EXECUTE FUNCTION paperboat.operator_region_public_ports_v1();

-- +goose StatementBegin
-- Whether a web tunnel or preview has a name, which then cannot lead to a region's ports.
CREATE FUNCTION paperboat.tunnel_region_name_taken_v1(wanted text) RETURNS boolean LANGUAGE sql STABLE AS $$
SELECT EXISTS (SELECT 1 FROM paperboat.tunnel_domains x WHERE x.hostname=wanted AND x.deleted_at IS NULL AND NOT x.port_only)
 OR EXISTS (SELECT 1 FROM paperboat.preview_domains x WHERE x.hostname=wanted AND x.deleted_at IS NULL)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The workspace's domains that lead to a region of its own edges, by name, and the region's name there. The Domains page asks for a CNAME
-- from <region>.<domain> to the region's name under Paperboat's domain (workspacedomain.regionRecords); these are the verified
-- domains whose record DNS has, without those where a web tunnel or preview already has the name.
CREATE FUNCTION paperboat.tunnel_region_domains_v1(wanted_kind text, wanted_id text, region text, base text) RETURNS TABLE(id text, name text) LANGUAGE sql STABLE AS $$
SELECT d.id,d.name FROM (SELECT w.id,rtrim(replace(region,'_','-'),'-')||'.'||w.hostname AS name,w.hostname,w.observed_records FROM paperboat.workspace_domains w
  WHERE w.ownership_state='verified' AND CASE WHEN wanted_kind='team' THEN w.owner_team_id=wanted_id ELSE w.owner_team_id IS NULL AND w.account_id=wanted_id END) d
 WHERE d.observed_records @> to_jsonb(d.name||' CNAME '||paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,true)||'.'||base)
  AND NOT paperboat.tunnel_region_name_taken_v1(d.name)
 ORDER BY d.hostname
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The host a new TCP or UDP tunnel in a region gets: <region>.<base>, on own edges <region>.<domain> while there is such a domain, else
-- Paperboat's name with the workspace's mark.
CREATE FUNCTION paperboat.tunnel_region_host_v1(wanted_kind text, wanted_id text, region text, own boolean, base text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce((SELECT d.name FROM paperboat.tunnel_region_domains_v1(wanted_kind,wanted_id,region,base) d WHERE own LIMIT 1),
 paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,own)||'.'||base)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A tunnel keeps the address it is made with: the region's record appearing in DNS later changes only what new ones get.
CREATE FUNCTION paperboat.tunnel_entry_domain_v1() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 kind text := CASE WHEN NEW.owner_team_id IS NULL THEN 'account' ELSE 'team' END;
 scope text := coalesce(NEW.owner_team_id,NEW.account_id);
BEGIN
 NEW.entry_domain_id := (SELECT d.id FROM paperboat.tunnel_region_domains_v1(kind,scope,NEW.entry_region,substring(NEW.stable_endpoint from position('.' in NEW.stable_endpoint)+1)) d
  WHERE EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=kind AND p.scope_id=scope) LIMIT 1);
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnel_entry_domain BEFORE UPDATE OF entry_region ON paperboat.tunnels FOR EACH ROW
 WHEN (NEW.entry_region IS DISTINCT FROM OLD.entry_region) EXECUTE FUNCTION paperboat.tunnel_entry_domain_v1();

DROP FUNCTION paperboat.tunnel_region_host_v1(text);
DROP FUNCTION paperboat.tunnel_entry_v1(text);
-- +goose StatementBegin
-- What a tunnel's address and status say about its entry region: the host of its address, the name people know the region by, and
-- whether an edge serves that address: one of the region, or any for a name on the owner's domain. No row for a tunnel without
-- TCP or UDP ports.
CREATE FUNCTION paperboat.tunnel_entry_v1(wanted_tunnel text) RETURNS TABLE(id text, host text, name text, online boolean) LANGUAGE sql STABLE AS $$
 SELECT t.region,h.host,
  CASE WHEN t.own THEN coalesce((SELECT r.name FROM paperboat.own_tunnel_regions_v1(t.kind,t.id) r WHERE r.id=t.region),t.region)
   ELSE coalesce((SELECT o.display_name FROM paperboat.operator_regions o WHERE o.id=t.region),t.region) END,
  EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE (n.region=t.region OR t.named) AND n.roles @> ARRAY['edge']::text[]
   AND n.state IN ('ready','draining') AND n.last_heartbeat_at>now()-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>now())
   AND CASE WHEN t.own THEN EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids)
      WHERE p.capability='tunnel' AND p.scope_kind=t.kind AND p.scope_id=t.id AND i.node_id=n.id AND i.state='active'
       AND (t.kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,t.id)))
     ELSE EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.operator_regions o ON o.id=m.region_id AND o.enabled
      WHERE m.node_id=n.id AND m.retired_at IS NULL) END)
 FROM (SELECT x.entry_region AS region,x.entry_domain_id AS domain,substring(x.stable_endpoint from position('.' in x.stable_endpoint)+1) AS base,
   EXISTS (SELECT 1 FROM paperboat.tunnel_domains d WHERE d.tunnel_id=x.id AND d.port_only AND d.deleted_at IS NULL) AS named,s.kind,s.id,EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p
   WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=s.kind AND p.scope_id=s.id) AS own
  FROM paperboat.tunnels x CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(x.owner_team_id,x.account_id) AS id) s
  WHERE x.id=wanted_tunnel AND x.entry_region IS NOT NULL AND EXISTS (SELECT 1 FROM paperboat.tunnel_routes r
   WHERE r.tunnel_id=x.id AND r.protocol IN ('tcp','udp') AND (r.deleted_at IS NULL OR x.desired_state='deleted'))) t
 CROSS JOIN LATERAL (SELECT coalesce((SELECT d.name FROM paperboat.tunnel_region_domains_v1(t.kind,t.id,t.region,t.base) d WHERE t.own AND d.id=t.domain),
  paperboat.tunnel_region_label_v1(t.kind,t.id,t.region,t.own)||'.'||t.base) AS host) h
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Under a domain of a workspace on its own edges, the names of its regions are for its TCP and UDP tunnels.
CREATE FUNCTION paperboat.refuse_region_domain_name_v1() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM paperboat.workspace_domains w
   CROSS JOIN LATERAL (SELECT CASE WHEN w.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(w.owner_team_id,w.account_id) AS id) s
   CROSS JOIN LATERAL paperboat.own_tunnel_regions_v1(s.kind,s.id) r
   WHERE w.id=NEW.workspace_domain_id AND NEW.hostname=rtrim(replace(r.id,'_','-'),'-')||'.'||w.hostname)
  AND (TG_TABLE_NAME='preview_domains' OR NOT EXISTS (SELECT 1 FROM paperboat.preview_domains p WHERE p.id=NEW.id)) THEN -- a preview kept as a tunnel keeps its name
  RAISE EXCEPTION '% is the address of your TCP and UDP tunnels in that region. Choose another name.', NEW.hostname
   USING ERRCODE='23505',CONSTRAINT='custom_hostname_region';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnel_domain_region_name BEFORE INSERT ON paperboat.tunnel_domains FOR EACH ROW
 WHEN (NOT NEW.port_only AND NEW.deleted_at IS NULL) EXECUTE FUNCTION paperboat.refuse_region_domain_name_v1();
CREATE TRIGGER preview_domain_region_name BEFORE INSERT ON paperboat.preview_domains FOR EACH ROW
 WHEN (NEW.deleted_at IS NULL) EXECUTE FUNCTION paperboat.refuse_region_domain_name_v1();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
