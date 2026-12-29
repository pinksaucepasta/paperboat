-- +goose Up
-- What decides about exit nodes reads the workspace's own offer. Replaced here: machine_exit_authorities (602),
-- team_machine_reached (1106), revoke_ended_network_access (604).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_exit_authorities(actor text, machine text)
    RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, o.team_id AS offered_in FROM machine_exit_offers o JOIN user_machines m ON m.id = o.machine_id
 JOIN users owner ON owner.id = m.user_id AND owner.status = 'active'
 WHERE o.machine_id = machine
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'exit'::text, h.id, 1::bigint, NULL::text FROM host h WHERE h.offered_in IS NULL AND h.owner_team_id IS NULL AND h.user_id = actor
 UNION ALL
 SELECT 'exit', h.id, 1, h.offered_in FROM host h WHERE h.offered_in IS NOT NULL AND team_exit_node_allowed(actor, h.offered_in, h.id);
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_machine_reached(actor text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT team_machine_bound_for(actor, team, machine) AND (
  EXISTS(SELECT 1 FROM unnest(ARRAY['private_access','inspect','replay','recording_view']) cap
   WHERE NOT isempty(workspace_policy_ports(actor, team, machine, cap)))
  OR EXISTS(SELECT 1 FROM machine_exit_offers o WHERE o.machine_id = machine AND o.team_id = team AND team_exit_node_allowed(actor, team, o.machine_id))
  OR EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND (n.scope = 'machine' OR n.kind <> 'port') AND service_reach_allowed(actor, team, n.id, NULL))));
END
$$;
-- +goose StatementEnd

-- An offer that ends revokes the exit sessions of its workspace, not those of another where the machine is still offered.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.revoke_ended_network_access() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
 source text := 'exit';
 service text;
 offered_in text;
BEGIN
 -- One table's columns are only read in its own branch: the other row type has no such field.
 IF TG_TABLE_NAME = 'machine_port_names' THEN
  source := 'lan_service'; service := OLD.id;
 ELSE
  offered_in := OLD.team_id;
 END IF;
 UPDATE paperboat.user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_permission_revoked',
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND a.user_machine_id=OLD.machine_id AND a.machine_service_source_kind=source
  AND CASE WHEN service IS NULL THEN a.team_id IS NOT DISTINCT FROM offered_in ELSE a.machine_service_source_id=service END;
 RETURN NULL;
END $$;
-- +goose StatementEnd

DROP TRIGGER user_machines_exit_offer_revokes ON paperboat.user_machines;
CREATE TRIGGER machine_exit_offers_revoke AFTER DELETE ON paperboat.machine_exit_offers
    FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_ended_network_access();

-- A machine that moves to another workspace takes no offer along, and one that leaves a team is offered there no more.
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_exit_offers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF TG_TABLE_NAME = 'user_machines' THEN
  DELETE FROM paperboat.machine_exit_offers WHERE machine_id = OLD.id;
 ELSE
  DELETE FROM paperboat.machine_exit_offers WHERE machine_id = OLD.resource_id AND team_id = OLD.team_id;
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_end_exit_offers AFTER UPDATE OF owner_team_id, user_id ON paperboat.user_machines
    FOR EACH ROW WHEN ((OLD.owner_team_id, OLD.user_id) IS DISTINCT FROM (NEW.owner_team_id, NEW.user_id)) EXECUTE FUNCTION paperboat.end_exit_offers();
CREATE TRIGGER team_binding_end_ends_exit_offer AFTER UPDATE OF active ON paperboat.team_resource_bindings
    FOR EACH ROW WHEN (OLD.resource_kind = 'machine' AND OLD.active AND NOT NEW.active) EXECUTE FUNCTION paperboat.end_exit_offers();
-- Once for the statement: a deleted team takes thousands of bindings with it.
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_exit_offers_of_deleted_bindings() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM paperboat.machine_exit_offers o USING deleted d WHERE d.resource_kind = 'machine' AND o.machine_id = d.resource_id AND o.team_id = d.team_id;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_binding_delete_ends_exit_offer AFTER DELETE ON paperboat.team_resource_bindings
    REFERENCING OLD TABLE AS deleted FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_exit_offers_of_deleted_bindings();

-- +goose Down
-- Forward only.
