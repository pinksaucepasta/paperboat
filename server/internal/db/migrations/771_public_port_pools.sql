-- +goose Up
-- A public port number is claimed once per pool of edges that can meet: 'global' is Paperboat's own edges, and
-- '<scope kind>:<scope id>' the self-hosted edges one account or team owns. A workspace on its own edges claims a number
-- in the pool of every owner whose servers it uses (a team's servers also serve its members' personal workspaces), so two
-- tunnels on one edge never share a number, and self-hosters take none of Paperboat's numbers.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
ALTER TABLE paperboat.tunnel_public_ports ADD COLUMN pool text NOT NULL DEFAULT 'global';
ALTER TABLE paperboat.tunnel_public_ports ALTER COLUMN pool DROP DEFAULT,
 DROP CONSTRAINT tunnel_public_ports_pkey, ADD PRIMARY KEY (port, pool);

-- +goose StatementBegin
-- The pools a workspace claims in, in lock order. The policy row is share-locked: a change of the workspace's edges
-- waits for the claims made under the old answer (and then sees them), or is waited for.
CREATE FUNCTION paperboat.public_port_pools_v1(wanted_kind text, wanted_id text) RETURNS text[] LANGUAGE plpgsql AS $$
DECLARE
 policy record;
BEGIN
 SELECT mode,installation_ids INTO policy FROM paperboat.selfhost_pool_policies
  WHERE capability='tunnel' AND scope_kind=wanted_kind AND scope_id=wanted_id FOR SHARE;
 IF NOT FOUND OR policy.mode<>'self-hosted-only' THEN
  RETURN ARRAY['global'];
 END IF;
 RETURN ARRAY(SELECT wanted_kind||':'||wanted_id UNION SELECT i.scope_kind||':'||i.scope_id FROM paperboat.selfhost_installations i
  WHERE i.id=ANY(policy.installation_ids) AND i.scope_kind<>'global' ORDER BY 1);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_public_port_pools_v1(wanted_tunnel text) RETURNS text[] LANGUAGE sql AS $$
 SELECT paperboat.public_port_pools_v1(CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END,coalesce(owner_team_id,account_id))
 FROM paperboat.tunnels WHERE id=wanted_tunnel;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The number a tunnel gets: the lowest nobody holds in any pool, so a workspace that changes its edges keeps its numbers;
-- once every number is held somewhere, the lowest free in the tunnel's own pools. NULL when there is none.
CREATE FUNCTION paperboat.free_public_port_v1(wanted_tunnel text, lowest integer, highest integer) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
 pools text[] := paperboat.tunnel_public_port_pools_v1(wanted_tunnel);
BEGIN
 RETURN coalesce(
  (SELECT n FROM generate_series(lowest,highest) n
   WHERE NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=n) ORDER BY n LIMIT 1),
  (SELECT n FROM generate_series(lowest,highest) n
   WHERE NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=n AND p.pool=ANY(pools)) ORDER BY n LIMIT 1));
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_public_port_claim_v1() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 holder text;
BEGIN
 IF TG_OP <> 'DELETE' AND NEW.protocol IN ('tcp','udp') AND NEW.desired_state <> 'deleted' THEN
  -- The update takes the row's lock, so a release of the other protocol at the same time waits or is waited for.
  WITH claimed AS (
   INSERT INTO paperboat.tunnel_public_ports AS claim(port,tunnel_id,pool)
   SELECT NEW.public_tcp_port,NEW.tunnel_id,p.name FROM unnest(paperboat.tunnel_public_port_pools_v1(NEW.tunnel_id)) p(name) ORDER BY p.name
   ON CONFLICT (port,pool) DO UPDATE SET port=claim.port RETURNING claim.tunnel_id)
  SELECT claimed.tunnel_id INTO holder FROM claimed WHERE claimed.tunnel_id <> NEW.tunnel_id LIMIT 1;
  IF FOUND THEN
   RAISE EXCEPTION 'public port % belongs to another tunnel', NEW.public_tcp_port
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
 END IF;
 IF TG_OP <> 'INSERT' AND OLD.protocol IN ('tcp','udp') AND OLD.desired_state <> 'deleted' THEN
  -- Two statements: the second one's snapshot is taken after the lock, so it sees a route committed meanwhile.
  PERFORM 1 FROM paperboat.tunnel_public_ports WHERE port=OLD.public_tcp_port AND tunnel_id=OLD.tunnel_id ORDER BY pool FOR UPDATE;
  DELETE FROM paperboat.tunnel_public_ports claim WHERE claim.port=OLD.public_tcp_port AND claim.tunnel_id=OLD.tunnel_id
   AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=OLD.tunnel_id AND r.public_tcp_port=OLD.public_tcp_port
    AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Claims every number of a workspace in the pools it now uses, or refuses when another tunnel holds one there.
CREATE FUNCTION paperboat.reclaim_public_ports_v1(wanted_kind text, wanted_id text, release_others boolean) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 pools text[] := paperboat.public_port_pools_v1(wanted_kind,wanted_id);
 mine text[] := ARRAY(SELECT t.id FROM paperboat.tunnels t WHERE (wanted_kind='team' AND t.owner_team_id=wanted_id)
  OR (wanted_kind='account' AND t.account_id=wanted_id AND t.owner_team_id IS NULL));
 taken record;
BEGIN
 WITH claimed AS (
  INSERT INTO paperboat.tunnel_public_ports AS claim(port,tunnel_id,pool)
  SELECT DISTINCT r.public_tcp_port,r.tunnel_id,p.name FROM paperboat.tunnel_routes r CROSS JOIN unnest(pools) p(name)
  WHERE r.tunnel_id=ANY(mine) AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted'
   AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports held WHERE held.port=r.public_tcp_port AND held.pool=p.name AND held.tunnel_id=r.tunnel_id)
  ORDER BY p.name,r.public_tcp_port
  ON CONFLICT (port,pool) DO UPDATE SET port=claim.port RETURNING claim.port,claim.tunnel_id)
 SELECT c.port,t.name INTO taken FROM claimed c
  JOIN paperboat.tunnel_routes r ON r.tunnel_id=ANY(mine) AND r.public_tcp_port=c.port AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted'
  JOIN paperboat.tunnels t ON t.id=r.tunnel_id WHERE c.tunnel_id <> ALL(mine) ORDER BY c.port LIMIT 1;
 IF FOUND THEN
  -- Shown to the user as it is (selfhost.portTaken).
  RAISE EXCEPTION 'Public port % of tunnel "%" is already used by another tunnel on the servers you are choosing. Delete that TCP or UDP route, make this change, then add the route again to get a new port.', taken.port, taken.name
   USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
 END IF;
 IF release_others THEN
  DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id=ANY(mine) AND pool <> ALL(pools);
 END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A change between Paperboat's edges and own ones happens only while the workspace's tunnels are stopped
-- (selfhost.refuseLiveEdgeChange), so the numbers of the old side are free at once. A server that only leaves the pool may
-- still be finishing with a running tunnel: that tunnel keeps its number there until its route is deleted.
CREATE FUNCTION paperboat.selfhost_policy_public_ports_v1() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 policy paperboat.selfhost_pool_policies;
BEGIN
 IF TG_OP='DELETE' THEN policy := OLD; ELSE policy := NEW; END IF;
 IF policy.capability='tunnel' THEN
  PERFORM paperboat.reclaim_public_ports_v1(policy.scope_kind,policy.scope_id,TG_OP <> 'UPDATE' OR OLD.mode <> NEW.mode);
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER selfhost_policy_public_ports AFTER INSERT OR DELETE OR UPDATE OF mode,installation_ids
ON paperboat.selfhost_pool_policies FOR EACH ROW EXECUTE FUNCTION paperboat.selfhost_policy_public_ports_v1();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
