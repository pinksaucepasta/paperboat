-- +goose Up
-- When somebody can no longer open a tunnel, the edges that serve it hear it at once: the transaction that takes the access
-- away marks the tunnel's assignments as changed, which answers each edge's held tunnel change request (migration 376), and
-- the edge asks again about every open connection of those routes. An edge also asks on its own clock, so what is not
-- here (a sign-out, a rule about one machine) and a lost notice only take longer.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_access_changed(tunnel_ids text[]) RETURNS void LANGUAGE sql AS $$
 WITH held AS (
  SELECT x.route_id, x.edge_node_id FROM paperboat.endpoint_edge_assignments x JOIN paperboat.endpoints e ON e.id = x.endpoint_id
  WHERE e.tunnel_id = ANY (tunnel_ids) AND x.desired = 'active' ORDER BY x.route_id, x.edge_node_id FOR UPDATE OF x)
 UPDATE paperboat.endpoint_edge_assignments x SET changed_at = clock_timestamp() FROM held
 WHERE x.route_id = held.route_id AND x.edge_node_id = held.edge_node_id;
$$;
-- +goose StatementEnd

-- Who a tunnel is shared with changed, or one of its access keys is gone.
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_viewers_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.tunnel_access_changed(ARRAY(SELECT DISTINCT resource_id FROM old_rows WHERE resource_kind = 'tunnel'));
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER viewer_policy_tells_edges AFTER UPDATE ON paperboat.browser_viewer_policies
 REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.tunnel_viewers_changed();
CREATE TRIGGER viewer_policy_deleted_tells_edges AFTER DELETE ON paperboat.browser_viewer_policies
 REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.tunnel_viewers_changed();
CREATE TRIGGER access_key_tells_edges AFTER DELETE ON paperboat.access_keys
 REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.tunnel_viewers_changed();
-- small-table
CREATE INDEX browser_viewer_policies_team ON paperboat.browser_viewer_policies (team_id) WHERE resource_kind = 'tunnel' AND team_id IS NOT NULL;

-- Somebody left a team: its tunnels, and those shared with it.
-- +goose StatementBegin
CREATE FUNCTION paperboat.team_member_gone() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE left_teams text[];
BEGIN
 IF TG_OP = 'DELETE' THEN
  SELECT array_agg(DISTINCT team_id) INTO left_teams FROM old_rows WHERE active;
 ELSE
  SELECT array_agg(DISTINCT o.team_id) INTO left_teams FROM old_rows o JOIN new_rows n USING (team_id, account_id) WHERE o.active AND NOT n.active;
 END IF;
 IF left_teams IS NULL THEN RETURN NULL; END IF;
 PERFORM paperboat.tunnel_access_changed(ARRAY(
  SELECT t.id FROM paperboat.tunnels t WHERE t.owner_team_id = ANY (left_teams) AND t.deleted_at IS NULL AND t.access_mode <> 'public'
  UNION SELECT v.resource_id FROM paperboat.browser_viewer_policies v WHERE v.resource_kind = 'tunnel' AND v.team_id = ANY (left_teams)
  -- Shared with the team: somebody who left may have made an access key of it.
  UNION SELECT b.resource_id FROM paperboat.team_resource_bindings b WHERE b.resource_kind = 'tunnel' AND b.active AND b.team_id = ANY (left_teams)));
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_member_gone_tells_edges AFTER UPDATE ON paperboat.team_members
 REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.team_member_gone();
CREATE TRIGGER team_member_deleted_tells_edges AFTER DELETE ON paperboat.team_members
 REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.team_member_gone();

-- A machine was removed: it could open its account's private tunnels.
-- +goose StatementBegin
CREATE FUNCTION paperboat.accessor_machine_gone() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.tunnel_access_changed(ARRAY(SELECT t.id FROM paperboat.tunnels t WHERE t.account_id = OLD.user_id AND t.deleted_at IS NULL AND t.access_mode <> 'public'));
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER machine_gone_tells_edges AFTER UPDATE OF revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW
 WHEN (OLD.revoked_at IS NULL AND OLD.deleted_at IS NULL AND (NEW.revoked_at IS NOT NULL OR NEW.deleted_at IS NOT NULL))
 EXECUTE FUNCTION paperboat.accessor_machine_gone();

-- +goose Down
-- Forward only.
SELECT 1;
