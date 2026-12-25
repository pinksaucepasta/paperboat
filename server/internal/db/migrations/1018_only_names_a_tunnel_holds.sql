-- +goose Up
-- A route is published, matched and signed in to only at a name its tunnel holds: the tunnel's own address, the one an
-- address change is moving it to, or a verified domain bound to it (custom). Every reader of tunnel_routes.match_hostname
-- and wildcard_suffix asks this function, so a stored row alone never puts a tunnel at somebody else's address. Whether a
-- custom name has its certificate is another question. It has no SET clause, so it is planned into the query that asks.
SET LOCAL lock_timeout = '5s';
CREATE FUNCTION paperboat.tunnel_has_name(wanted_tunnel text, wanted_name text) RETURNS TABLE(custom boolean) LANGUAGE sql STABLE AS $$
 SELECT false FROM paperboat.tunnels t WHERE t.id = wanted_tunnel AND t.stable_endpoint = 'https://' || wanted_name
 UNION ALL
 SELECT false FROM paperboat.tunnel_address_holds h WHERE h.hostname = wanted_name AND h.tunnel_id = wanted_tunnel AND h.kind = 'incoming'
 UNION ALL
 SELECT true FROM paperboat.tunnel_domains d JOIN paperboat.workspace_domains wd ON wd.id = d.workspace_domain_id AND wd.ownership_state = 'verified'
  WHERE d.hostname = wanted_name AND d.tunnel_id = wanted_tunnel AND d.deleted_at IS NULL AND d.conflict_state = 'clear'
$$;
-- A path the edge can match on (edge/internal/route normalizeRequestPath): it refuses a whole snapshot over any other.
CREATE FUNCTION paperboat.tunnel_path_prefix_valid(prefix text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT COALESCE(prefix, '') = '' OR prefix LIKE '/%' AND prefix !~ '//|[?#\r\n]|/\.\.?(/|$)'
$$;

-- +goose Down
DROP FUNCTION paperboat.tunnel_path_prefix_valid(text);
DROP FUNCTION paperboat.tunnel_has_name(text, text);
