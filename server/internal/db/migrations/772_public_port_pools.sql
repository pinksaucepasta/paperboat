-- +goose Up
-- A public port number is claimed once per pool of edges that can meet: a tunnel on Paperboat's edges claims it in the
-- tunnel's own tunnels.public_port_pool, and '<scope kind>:<scope id>' is the self-hosted edges one account or team owns.
-- A workspace on its own edges claims a number in the pool of every owner whose servers it uses (a team's servers also serve
-- its members' personal workspaces), so two tunnels on one edge never share a number, and self-hosters take none of
-- Paperboat's numbers. A released number stays with its last owner for a day: clients and resolvers keep old addresses far longer than a DNS answer lives.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
-- No foreign key: the hold outlives the tunnel's row. Deleting a tunnel deletes its routes, whose trigger releases.
ALTER TABLE paperboat.tunnel_public_ports ADD COLUMN pool text NOT NULL DEFAULT 'paperboat-1', ADD COLUMN owner text NOT NULL DEFAULT '',
 ADD COLUMN released_at timestamptz, DROP CONSTRAINT tunnel_public_ports_tunnel_id_fkey;
ALTER TABLE paperboat.tunnel_public_ports ALTER COLUMN pool DROP DEFAULT, ALTER COLUMN owner DROP DEFAULT,
 DROP CONSTRAINT tunnel_public_ports_pkey, ADD PRIMARY KEY (port, pool);

-- +goose StatementBegin
CREATE FUNCTION paperboat.public_port_hold_v1() RETURNS interval LANGUAGE sql IMMUTABLE AS $$ SELECT interval '24 hours' $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The pools a workspace on its own edges claims in, in lock order; NULL on Paperboat's edges, where each tunnel claims in its
-- public_port_pool. The policy row is share-locked: a change of the workspace's edges waits for the claims made under the old answer (and then sees them), or is waited for.
CREATE FUNCTION paperboat.own_port_pools_v1(wanted_kind text, wanted_id text) RETURNS text[] LANGUAGE plpgsql AS $$
DECLARE
 policy record;
BEGIN
 SELECT mode,installation_ids INTO policy FROM paperboat.selfhost_pool_policies
  WHERE capability='tunnel' AND scope_kind=wanted_kind AND scope_id=wanted_id FOR SHARE;
 IF NOT FOUND OR policy.mode<>'self-hosted-only' THEN
  RETURN NULL;
 END IF;
 RETURN ARRAY(SELECT wanted_kind||':'||wanted_id UNION SELECT i.scope_kind||':'||i.scope_id FROM paperboat.selfhost_installations i
  WHERE i.id=ANY(policy.installation_ids) AND i.scope_kind<>'global' ORDER BY 1);
END $$;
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
-- The number a tunnel's next public route gets: the lowest nobody holds in any pool, so a workspace that changes its edges
-- keeps its numbers; once every number is held somewhere, the lowest free in the tunnel's own pools. NULL when there is none.
CREATE FUNCTION paperboat.free_public_port_v1(wanted_tunnel text, lowest integer, highest integer) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
 scope record;
 pools text[];
 found_port integer;
BEGIN
 SELECT CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(owner_team_id,account_id) AS id,public_port_pool
  INTO scope FROM paperboat.tunnels WHERE id=wanted_tunnel;
 pools := coalesce(paperboat.own_port_pools_v1(scope.kind,scope.id),ARRAY[scope.public_port_pool]);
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
  SELECT CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(owner_team_id,account_id) AS id,public_port_pool
   INTO scope FROM paperboat.tunnels WHERE id=NEW.tunnel_id;
  IF NOT paperboat.claim_public_port_v1(NEW.public_tcp_port,NEW.tunnel_id,scope.kind||':'||scope.id,
   coalesce(paperboat.own_port_pools_v1(scope.kind,scope.id),ARRAY[scope.public_port_pool])) THEN
   RAISE EXCEPTION 'public port % belongs to another tunnel', NEW.public_tcp_port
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
-- Claims every number of a workspace in the pools it now uses and releases it (with the hold) everywhere else; refuses
-- when another tunnel has one of them there.
CREATE FUNCTION paperboat.reclaim_public_ports_v1(wanted_kind text, wanted_id text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 own text[] := paperboat.own_port_pools_v1(wanted_kind,wanted_id);
 mine text[] := ARRAY(SELECT t.id FROM paperboat.tunnels t WHERE (wanted_kind='team' AND t.owner_team_id=wanted_id)
  OR (wanted_kind='account' AND t.account_id=wanted_id AND t.owner_team_id IS NULL));
 held record;
BEGIN
 FOR held IN SELECT DISTINCT r.public_tcp_port AS port,r.tunnel_id,t.name,coalesce(own,ARRAY[t.public_port_pool]) AS pools FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
  WHERE r.tunnel_id=ANY(mine) AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted'
   AND EXISTS (SELECT 1 FROM unnest(coalesce(own,ARRAY[t.public_port_pool])) p(name) WHERE NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c
    WHERE c.port=r.public_tcp_port AND c.pool=p.name AND c.tunnel_id=r.tunnel_id AND c.released_at IS NULL))
  ORDER BY 1 LOOP
  IF NOT paperboat.claim_public_port_v1(held.port,held.tunnel_id,wanted_kind||':'||wanted_id,held.pools) THEN
   -- Shown to the user as it is (selfhost.portTaken).
   RAISE EXCEPTION 'Public port % of tunnel "%" is already used by another tunnel on the servers you are choosing. Delete that TCP or UDP route, make this change, then add the route again to get a new port.', held.port, held.name
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
 END LOOP;
 UPDATE paperboat.tunnel_public_ports claim SET released_at=now() FROM paperboat.tunnels t WHERE t.id=claim.tunnel_id AND t.id=ANY(mine)
  AND claim.pool <> ALL(coalesce(own,ARRAY[t.public_port_pool])) AND claim.released_at IS NULL;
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
CREATE TRIGGER selfhost_policy_public_ports AFTER INSERT OR DELETE OR UPDATE OF mode,installation_ids
ON paperboat.selfhost_pool_policies FOR EACH ROW EXECUTE FUNCTION paperboat.selfhost_policy_public_ports_v1();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
