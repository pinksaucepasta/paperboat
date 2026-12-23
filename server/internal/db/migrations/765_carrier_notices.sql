-- +goose Up
-- An edge's carrier pull reads again only the carriers something changed about (runtimeattachment PullSince). Everything
-- runtime_carrier_valid reads therefore notifies 'carrier:<route>' in the transaction that changes it, or 'carrier:' alone when
-- many routes may be concerned (migrations 766 to 773); a missing notice costs at most the minute until the next whole read.
-- An observation that changed nothing else writes only observed_at, which no pull shows.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_carrier_route() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || CASE WHEN TG_OP = 'DELETE' THEN OLD.route_id ELSE NEW.route_id END);
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_all_carriers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:');
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER runtime_carrier_attachments_notify AFTER INSERT OR DELETE ON paperboat.runtime_carrier_attachments FOR EACH ROW EXECUTE FUNCTION paperboat.notify_carrier_route();
CREATE TRIGGER runtime_carrier_attachments_notify_update AFTER UPDATE ON paperboat.runtime_carrier_attachments FOR EACH ROW
 WHEN ((OLD.ready, OLD.expires_at, OLD.drain_until, OLD.session_id, OLD.generation, OLD.edge_process_epoch, OLD.admission) IS DISTINCT FROM (NEW.ready, NEW.expires_at, NEW.drain_until, NEW.session_id, NEW.generation, NEW.edge_process_epoch, NEW.admission))
 EXECUTE FUNCTION paperboat.notify_carrier_route();

-- +goose Down
-- Forward only.
