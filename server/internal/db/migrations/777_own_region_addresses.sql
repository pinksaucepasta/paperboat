-- +goose Up
-- TCP and UDP tunnels in a region of the workspace's own edges are at <region>.<the workspace's domain> while DNS has that region's
-- record (the Domains page lists it), else at the IP address of an edge there. No name of Paperboat's: 772's own-<region>-<mark> is
-- only what the record points to.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_domains triggers lock shared 443 names

-- +goose StatementBegin
-- Whether a web tunnel or preview has a name, which then cannot lead to a region's ports.
CREATE FUNCTION paperboat.tunnel_region_name_taken_v1(wanted text) RETURNS boolean LANGUAGE sql STABLE AS $$
SELECT EXISTS (SELECT 1 FROM paperboat.tunnel_domains x WHERE x.hostname=wanted AND x.deleted_at IS NULL)
 OR EXISTS (SELECT 1 FROM paperboat.preview_domains x WHERE x.hostname=wanted AND x.deleted_at IS NULL)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The address of a region of a workspace's own edges without a DNS record: the IP of its first edge, by age, that serves (else that
-- is known); IPv4 where there is one. Every edge of the region listens on every number. NULL until an edge's address is verified.
CREATE FUNCTION paperboat.own_region_ip_v1(wanted_kind text, wanted_id text, wanted_region text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6)) FROM paperboat.selfhost_pool_policies p
 JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
  AND (p.scope_kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,p.scope_id))
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.region=wanted_region
 WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id
  AND n.public_ingress_verified_at IS NOT NULL AND coalesce(n.public_ingress_ipv4,n.public_ingress_ipv6) IS NOT NULL
 ORDER BY (n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds') IS TRUE DESC,
  n.public_ingress_ipv4 IS NULL,i.created_at,i.id LIMIT 1
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The host of a region's TCP and UDP addresses. Paperboat's: <region>.<base>. The workspace's own: <region>.<domain> while DNS has the
-- record the Domains page asks for, a CNAME to the region's name under Paperboat's domain (workspacedomain.regionRecords), under the
-- first verified domain by name where no web tunnel or preview has the name; else an edge's IP address, '' while none is known.
CREATE FUNCTION paperboat.tunnel_region_host_v1(wanted_kind text, wanted_id text, region text, own boolean, base text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT CASE WHEN NOT own THEN paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,false)||'.'||base ELSE coalesce(
 (SELECT d.name FROM (SELECT rtrim(replace(region,'_','-'),'-')||'.'||w.hostname AS name,w.hostname,w.observed_records FROM paperboat.workspace_domains w
   WHERE w.ownership_state='verified' AND CASE WHEN wanted_kind='team' THEN w.owner_team_id=wanted_id ELSE w.owner_team_id IS NULL AND w.account_id=wanted_id END) d
  WHERE d.observed_records @> to_jsonb(d.name||' CNAME '||paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,true)||'.'||base)
   AND NOT paperboat.tunnel_region_name_taken_v1(d.name) ORDER BY d.hostname LIMIT 1),
 paperboat.own_region_ip_v1(wanted_kind,wanted_id,region),'') END
$$;
-- +goose StatementEnd

DROP FUNCTION paperboat.tunnel_region_host_v1(text);
DROP FUNCTION paperboat.tunnel_entry_v1(text);
-- +goose StatementBegin
-- What a tunnel's address and status say about its entry region: the host of its address, the name people know the region by, and
-- whether an edge of it serves. No row for a tunnel without TCP or UDP ports.
CREATE FUNCTION paperboat.tunnel_entry_v1(wanted_tunnel text) RETURNS TABLE(id text, host text, name text, online boolean) LANGUAGE sql STABLE AS $$
 SELECT t.region,paperboat.tunnel_region_host_v1(t.kind,t.id,t.region,t.own,t.base),
  CASE WHEN t.own THEN coalesce((SELECT r.name FROM paperboat.own_tunnel_regions_v1(t.kind,t.id) r WHERE r.id=t.region),t.region)
   ELSE coalesce((SELECT o.display_name FROM paperboat.operator_regions o WHERE o.id=t.region),t.region) END,
  EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.region=t.region AND n.roles @> ARRAY['edge']::text[]
   AND n.state IN ('ready','draining') AND n.last_heartbeat_at>now()-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>now())
   AND CASE WHEN t.own THEN EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids)
      WHERE p.capability='tunnel' AND p.scope_kind=t.kind AND p.scope_id=t.id AND i.node_id=n.id AND i.state='active'
       AND (t.kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,t.id)))
     ELSE EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.operator_regions o ON o.id=m.region_id AND o.enabled
      WHERE m.node_id=n.id AND m.retired_at IS NULL) END)
 FROM (SELECT x.entry_region AS region,substring(x.stable_endpoint from position('.' in x.stable_endpoint)+1) AS base,s.kind,s.id,EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p
   WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=s.kind AND p.scope_id=s.id) AS own
  FROM paperboat.tunnels x CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(x.owner_team_id,x.account_id) AS id) s
  WHERE x.id=wanted_tunnel AND x.entry_region IS NOT NULL AND EXISTS (SELECT 1 FROM paperboat.tunnel_routes r
   WHERE r.tunnel_id=x.id AND r.protocol IN ('tcp','udp') AND (r.deleted_at IS NULL OR x.desired_state='deleted'))) t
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
 WHEN (NEW.deleted_at IS NULL) EXECUTE FUNCTION paperboat.refuse_region_domain_name_v1();
CREATE TRIGGER preview_domain_region_name BEFORE INSERT ON paperboat.preview_domains FOR EACH ROW
 WHEN (NEW.deleted_at IS NULL) EXECUTE FUNCTION paperboat.refuse_region_domain_name_v1();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
