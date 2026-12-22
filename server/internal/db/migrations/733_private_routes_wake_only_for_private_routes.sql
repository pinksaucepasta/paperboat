-- +goose Up
-- Every start, stop and carrier change of any preview or tunnel moved the account's private_routes topic, so each machine
-- of the account answered its held wait and read its private routes again (~940 times an hour for each machine of one
-- account), although that answer (ListPrivateAccessRoutesForMachineV1) holds private previews and tunnels only and nearly
-- all are public. private_routes now moves only for a resource that is, or just was, not public. The phone app shows a
-- public preview's state too: the same events move preview_routes, which only the app's account wait hears ('app:' key).
-- Prior art: headscale hscontrol/mapper/batcher.go (a change is queued for the nodes it concerns, not for every node).
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_preview_routes(account_ids text[]) RETURNS void
    LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.account_topic_bumps(account_id, topic)
  SELECT u.id, 'preview_routes' FROM paperboat.users u WHERE u.id = ANY (account_ids)
  RETURNING account_id)
 SELECT pg_notify('machine_events','app:'||account_id) FROM bumped;
$$;
-- +goose StatementEnd
-- The accounts of those of endpoint_ids a machine may open privately: not public on the resource or in a tunnel's viewer policy.
-- +goose StatementBegin
CREATE FUNCTION paperboat.privately_open_accounts(endpoint_ids text[]) RETURNS SETOF text
    LANGUAGE sql STABLE AS $$
 SELECT DISTINCT e.account_id FROM paperboat.endpoints e
 LEFT JOIN paperboat.preview_leases p ON p.id = e.preview_lease_id
 LEFT JOIN paperboat.tunnels t ON t.id = e.tunnel_id
 WHERE e.id = ANY (endpoint_ids) AND (e.access_mode <> 'public' OR p.access_mode <> 'public' OR t.access_mode <> 'public'
  OR EXISTS(SELECT 1 FROM paperboat.browser_viewer_policies v WHERE v.resource_kind = 'tunnel' AND v.resource_id = e.tunnel_id AND v.audience <> 'public'));
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_endpoint_routes(endpoint_ids text[]) RETURNS void
    LANGUAGE plpgsql AS $$
BEGIN
  IF cardinality(endpoint_ids) = 0 THEN RETURN; END IF;
  PERFORM paperboat.publish_preview_routes(ARRAY(SELECT DISTINCT account_id FROM paperboat.endpoints WHERE id = ANY (endpoint_ids)));
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT paperboat.privately_open_accounts(endpoint_ids)), 'private_routes');
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_endpoint() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_endpoint_routes(ARRAY[NEW.endpoint_id]);
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_assignments() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM paperboat.publish_endpoint_routes(ARRAY(SELECT DISTINCT endpoint_id FROM new_rows));
  ELSE
    PERFORM paperboat.publish_endpoint_routes(ARRAY(SELECT DISTINCT c.endpoint_id FROM (
      SELECT route_id, edge_node_id, endpoint_id, desired, observed_ready, generation, carrier_session_id, edge_process_epoch FROM new_rows
      EXCEPT SELECT route_id, edge_node_id, endpoint_id, desired, observed_ready, generation, carrier_session_id, edge_process_epoch FROM old_rows) c));
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_endpoints() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE changed text[]; open_accounts text[];
BEGIN
  -- the changed rows as they are and as they were: one that just became public was open to machines until now
  SELECT array_agg(DISTINCT c.id), array_agg(DISTINCT c.account_id) FILTER (WHERE c.access_mode <> 'public') INTO changed, open_accounts FROM (
    (SELECT id, account_id, desired_state, access_mode FROM new_rows EXCEPT SELECT id, account_id, desired_state, access_mode FROM old_rows)
    UNION ALL
    (SELECT id, account_id, desired_state, access_mode FROM old_rows EXCEPT SELECT id, account_id, desired_state, access_mode FROM new_rows)) c;
  IF changed IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.publish_preview_routes(ARRAY(SELECT DISTINCT account_id FROM paperboat.endpoints WHERE id = ANY (changed)));
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT unnest(open_accounts) UNION SELECT paperboat.privately_open_accounts(changed)), 'private_routes');
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_leases() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE accounts text[]; open_accounts text[];
BEGIN
  SELECT array_agg(DISTINCT c.account_id), array_agg(DISTINCT c.account_id) FILTER (WHERE c.access_mode <> 'public') INTO accounts, open_accounts FROM (
    (SELECT id, account_id, terminal_state, access_mode FROM new_rows EXCEPT SELECT id, account_id, terminal_state, access_mode FROM old_rows)
    UNION ALL
    (SELECT id, account_id, terminal_state, access_mode FROM old_rows EXCEPT SELECT id, account_id, terminal_state, access_mode FROM new_rows)) c;
  IF accounts IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.publish_preview_routes(accounts);
  PERFORM paperboat.publish_account_topic(open_accounts, 'private_routes');
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_carriers() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE accounts text[]; machines text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    SELECT array_agg(DISTINCT account_id), array_agg(DISTINCT machine_id) INTO accounts, machines FROM new_rows;
  ELSE
    SELECT array_agg(DISTINCT c.account_id), array_agg(DISTINCT c.machine_id) INTO accounts, machines FROM (
      SELECT route_id, account_id, machine_id, session_id, edge_process_epoch, admission - 'expires_at' AS admission FROM new_rows
      EXCEPT SELECT route_id, account_id, machine_id, session_id, edge_process_epoch, admission - 'expires_at' FROM old_rows) c;
  END IF;
  IF accounts IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.publish_preview_routes(accounts);
  -- A carrier serves its machine's private routes only; the machine's public previews are nobody's.
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT paperboat.privately_open_accounts(ARRAY(
    SELECT e.id FROM paperboat.endpoints e WHERE e.agent_machine_id = ANY (machines) AND (e.kind = 'tunnel' OR e.access_mode <> 'public')
     AND e.desired_state = 'active'))), 'private_routes');
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_account() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN -- tunnels
  PERFORM paperboat.publish_preview_routes(ARRAY[NEW.account_id]);
  IF OLD.access_mode <> 'public' OR NEW.access_mode <> 'public'
   OR EXISTS(SELECT 1 FROM paperboat.browser_viewer_policies v WHERE v.resource_kind = 'tunnel' AND v.resource_id = NEW.id AND v.audience <> 'public') THEN
    PERFORM paperboat.publish_account_topic(ARRAY[NEW.account_id], 'private_routes');
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_tunnel() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_endpoint_routes(ARRAY(SELECT id FROM paperboat.endpoints WHERE tunnel_id = NEW.tunnel_id));
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_routes_viewer_policy() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_preview_routes(ARRAY[NEW.owner_account_id]);
  IF NEW.audience <> 'public' OR (TG_OP = 'UPDATE' AND OLD.audience <> 'public')
   OR (NEW.resource_kind = 'tunnel' AND EXISTS(SELECT 1 FROM paperboat.tunnels t WHERE t.id = NEW.resource_id AND t.access_mode <> 'public')) THEN
    PERFORM paperboat.publish_account_topic(ARRAY[NEW.owner_account_id], 'private_routes');
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
