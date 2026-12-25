-- +goose Up
-- See migration 785. Heartbeats change none of these columns.
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER control_tunnel_nodes_notify_carriers AFTER UPDATE ON paperboat.control_tunnel_nodes FOR EACH ROW
 WHEN ((OLD.process_epoch, OLD.state, OLD.ready, OLD.drain_deadline, OLD.roles, OLD.transports, OLD.allowed_account_ids, OLD.tls_spki_sha256, OLD.region) IS DISTINCT FROM (NEW.process_epoch, NEW.state, NEW.ready, NEW.drain_deadline, NEW.roles, NEW.transports, NEW.allowed_account_ids, NEW.tls_spki_sha256, NEW.region))
 EXECUTE FUNCTION paperboat.notify_all_carriers();

-- +goose Down
-- Forward only.
