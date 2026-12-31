-- +goose Up
-- The region of a TCP or UDP tunnel can be named only among two own regions a person picked, and a workspace that changes between
-- Paperboat's nodes and its own is never held up by a port number that is taken there.
SET LOCAL lock_timeout = '5s';

-- The regions a person may name for a new TCP or UDP tunnel: the workspace's own pair, when they picked it by hand. Everywhere else the
-- first region of the pair, the closer one, is taken (default_tunnel_region_v1).
-- +goose StatementBegin
CREATE FUNCTION paperboat.pickable_tunnel_regions_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, name text, online boolean, rank bigint)
LANGUAGE sql STABLE AS $$
 SELECT r.id,r.name,r.online,r.rank FROM paperboat.workspace_edge_sets s
 CROSS JOIN LATERAL paperboat.own_tunnel_regions_v1(wanted_kind,wanted_id) r
 WHERE s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND s.mode='self-hosted-only' AND s.chosen AND r.id=ANY(s.regions)
$$;
-- +goose StatementEnd

-- Migration 772's function. A tunnel that comes from the other kind of nodes gets a new address anyway, so a number that is taken there
-- is replaced by a free one. Among nodes of one kind the address stays, and a taken number refuses the change.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.move_public_ports_v1(wanted_tunnel text, wanted_owner text, pools text[]) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 held record;
 switched boolean := EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=wanted_tunnel AND c.released_at IS NULL
  AND (position(':' in c.pool)>0)<>(position(':' in pools[1])>0)); -- only pools of own nodes have a ':'
 fresh integer;
BEGIN
 FOR held IN SELECT DISTINCT r.public_tcp_port AS port,t.name FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
  WHERE r.tunnel_id=wanted_tunnel AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted' ORDER BY 1 LOOP
  CONTINUE WHEN paperboat.claim_public_port_v1(held.port,wanted_tunnel,wanted_owner,pools);
  IF switched THEN
   PERFORM pg_advisory_xact_lock(1885686836); -- as CreateTunnelRoute: held before a number is chosen
   fresh := paperboat.free_public_port_v1(wanted_tunnel,10000,59999,''); -- edgeports.PublicTCPMin and PublicTCPMax
  END IF;
  IF fresh IS NULL THEN
   -- Shown to the user as it is (selfhost.portTaken, tunnelv1.translate).
   RAISE EXCEPTION 'Public port % of tunnel "%" is already used by another tunnel in the region it has to move to. Delete that TCP or UDP route or the tunnel, make this change, then add it again to get a new port.', held.port, held.name
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
  -- tunnel_public_port_claim_v1 claims the new number and releases the old one in every pool.
  UPDATE paperboat.tunnel_routes SET public_tcp_port=fresh,updated_at=now()
   WHERE tunnel_id=wanted_tunnel AND public_tcp_port=held.port AND protocol IN ('tcp','udp') AND desired_state <> 'deleted';
  fresh := NULL;
 END LOOP;
 IF switched THEN -- nothing leads to the old region any more: its numbers are anybody's at once
  DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id=wanted_tunnel AND pool<>ALL(pools);
 END IF;
 UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE tunnel_id=wanted_tunnel AND released_at IS NULL AND pool<>ALL(pools);
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
