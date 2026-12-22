-- +goose Up
-- An exit node offer that ends revokes the exit sessions through that machine (604's function).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER user_machines_exit_offer_revokes AFTER UPDATE OF exit_node_offered ON paperboat.user_machines
    FOR EACH ROW WHEN (OLD.exit_node_offered AND NOT NEW.exit_node_offered) EXECUTE FUNCTION paperboat.revoke_ended_network_access();

-- +goose Down
-- Forward only.
