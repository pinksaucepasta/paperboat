-- +goose Up
-- A tunnel's names under the global tunnel domain are its rows in managed_hostnames: its own address and the ones added to it.
-- A name is free for anyone once its tunnel is deleted or expired, or the tunnel's last route at it is gone. A paused tunnel, or one
-- whose machine is offline, keeps its names.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.managed_hostnames DROP CONSTRAINT managed_hostname_owner;

-- 'released': an edge may route a freed name to its old machine until it fetched the next snapshot, so for two minutes
-- only the workspace that had it can take it (tunnelv1 releaseNameTx).
ALTER TABLE paperboat.tunnel_address_holds DROP CONSTRAINT tunnel_address_holds_kind_check;
ALTER TABLE paperboat.tunnel_address_holds ADD CONSTRAINT tunnel_address_holds_kind_check CHECK (kind IN ('incoming','retired','released')) NOT VALID;

CREATE OR REPLACE FUNCTION paperboat.tunnel_has_name(wanted_tunnel text, wanted_name text) RETURNS TABLE(custom boolean) LANGUAGE sql STABLE AS $$
 -- The name of a machine's own private tunnel is its machine's.
 SELECT false FROM paperboat.managed_hostnames m WHERE m.hostname = wanted_name AND (m.resource_kind = 'tunnel' AND m.resource_id = wanted_tunnel
  OR m.resource_kind <> 'tunnel' AND EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE t.id = wanted_tunnel AND t.stable_endpoint = 'https://' || wanted_name))
 UNION ALL
 SELECT false FROM paperboat.tunnel_address_holds h WHERE h.hostname = wanted_name AND h.tunnel_id = wanted_tunnel AND h.kind = 'incoming'
 UNION ALL
 SELECT true FROM paperboat.tunnel_domains d JOIN paperboat.workspace_domains wd ON wd.id = d.workspace_domain_id AND wd.ownership_state = 'verified'
  WHERE d.hostname = wanted_name AND d.tunnel_id = wanted_tunnel AND d.deleted_at IS NULL AND d.conflict_state = 'clear'
$$;

-- Gives up the names the tunnel no longer uses: all of a deleted or expired one's, else those without a route.
CREATE FUNCTION paperboat.release_tunnel_names(gone_tunnel text) RETURNS void LANGUAGE sql AS $$
 WITH freed AS (
  DELETE FROM paperboat.managed_hostnames m WHERE m.resource_kind = 'tunnel' AND m.resource_id = gone_tunnel
   AND NOT EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE t.id = gone_tunnel AND t.deleted_at IS NULL AND t.summary_code <> 'expired'
    AND (t.stable_endpoint = 'https://' || m.hostname
     OR EXISTS (SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id = t.id AND r.deleted_at IS NULL AND r.match_hostname = m.hostname)))
  RETURNING m.hostname)
 INSERT INTO paperboat.tunnel_address_holds AS h (hostname, tunnel_id, kind, until)
 SELECT hostname, gone_tunnel, 'released', now() + interval '2 minutes' FROM freed
 ON CONFLICT (hostname) DO UPDATE SET tunnel_id = EXCLUDED.tunnel_id, operation_id = NULL, kind = 'released', until = EXCLUDED.until, created_at = now()
$$;
-- +goose StatementBegin
CREATE FUNCTION paperboat.release_ended_tunnel_names() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.release_tunnel_names(OLD.id);
 RETURN NULL;
END $$;
-- What the edges refused at a name before belongs to whoever had it then (274 counts by name).
CREATE FUNCTION paperboat.forget_name_refusals() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM paperboat.edge_refusals WHERE hostname = NEW.hostname;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnels_release_names AFTER UPDATE OF deleted_at ON paperboat.tunnels
 FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL) EXECUTE FUNCTION paperboat.release_ended_tunnel_names();
CREATE TRIGGER tunnels_release_names_expired AFTER UPDATE OF summary_code ON paperboat.tunnels
 FOR EACH ROW WHEN (OLD.summary_code <> 'expired' AND NEW.summary_code = 'expired') EXECUTE FUNCTION paperboat.release_ended_tunnel_names();
CREATE TRIGGER tunnels_release_names_delete AFTER DELETE ON paperboat.tunnels
 FOR EACH ROW EXECUTE FUNCTION paperboat.release_ended_tunnel_names();
CREATE TRIGGER managed_hostname_new_holder AFTER INSERT ON paperboat.managed_hostnames
 FOR EACH ROW WHEN (NEW.resource_kind = 'tunnel') EXECUTE FUNCTION paperboat.forget_name_refusals();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER managed_hostname_new_holder ON paperboat.managed_hostnames;
DROP TRIGGER tunnels_release_names_delete ON paperboat.tunnels;
DROP TRIGGER tunnels_release_names_expired ON paperboat.tunnels;
DROP TRIGGER tunnels_release_names ON paperboat.tunnels;
DROP FUNCTION paperboat.forget_name_refusals();
DROP FUNCTION paperboat.release_ended_tunnel_names();
DROP FUNCTION paperboat.release_tunnel_names(text);
CREATE OR REPLACE FUNCTION paperboat.tunnel_has_name(wanted_tunnel text, wanted_name text) RETURNS TABLE(custom boolean) LANGUAGE sql STABLE AS $$
 SELECT false FROM paperboat.tunnels t WHERE t.id = wanted_tunnel AND t.stable_endpoint = 'https://' || wanted_name
 UNION ALL
 SELECT false FROM paperboat.tunnel_address_holds h WHERE h.hostname = wanted_name AND h.tunnel_id = wanted_tunnel AND h.kind = 'incoming'
 UNION ALL
 SELECT true FROM paperboat.tunnel_domains d JOIN paperboat.workspace_domains wd ON wd.id = d.workspace_domain_id AND wd.ownership_state = 'verified'
  WHERE d.hostname = wanted_name AND d.tunnel_id = wanted_tunnel AND d.deleted_at IS NULL AND d.conflict_state = 'clear'
$$;
ALTER TABLE paperboat.tunnel_address_holds DROP CONSTRAINT tunnel_address_holds_kind_check;
ALTER TABLE paperboat.tunnel_address_holds ADD CONSTRAINT tunnel_address_holds_kind_check CHECK (kind IN ('incoming','retired')) NOT VALID;
ALTER TABLE paperboat.managed_hostnames ADD CONSTRAINT managed_hostname_owner UNIQUE (resource_kind, resource_id, port, domain);
