-- +goose Up
-- A service that gets another target ends the sessions granted to the old one, as unpublishing it does (604).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER machine_port_names_moved_revoke_lan_access AFTER UPDATE OF target ON paperboat.machine_port_names
    FOR EACH ROW WHEN (OLD.kind <> 'port' AND OLD.target IS DISTINCT FROM NEW.target) EXECUTE FUNCTION paperboat.revoke_ended_network_access();

-- +goose Down
-- Forward only.
