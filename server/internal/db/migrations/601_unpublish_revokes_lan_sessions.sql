-- +goose Up
-- Unpublishing a LAN service ends the sessions granted to it at once, as a policy change does
-- (revoke_invalid_team_machine_access): the revoked rows wake the machine, which closes the flows, instead of
-- waiting for its next authorize poll. 602 does the same for an exit node offer that ends.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION paperboat.revoke_ended_network_access() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 UPDATE paperboat.user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_permission_revoked',
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND CASE TG_TABLE_NAME
  WHEN 'machine_port_names' THEN a.user_machine_id=OLD.machine_id AND a.machine_service_source_kind='lan_service' AND a.machine_service_source_id=OLD.id
  ELSE a.user_machine_id=OLD.id AND a.machine_service_source_kind='exit' END;
 RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER machine_port_names_revoke_lan_access AFTER DELETE ON paperboat.machine_port_names
    FOR EACH ROW WHEN (OLD.kind IN ('host', 'subnet')) EXECUTE FUNCTION paperboat.revoke_ended_network_access();

-- +goose Down
-- Forward only.
