-- +goose Up
-- See migration 765. Tables an operator or an owner of self-hosted servers changes now and then.
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER operator_regions_notify_carriers AFTER UPDATE OF enabled ON paperboat.operator_regions FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER selfhost_installations_notify_carriers AFTER INSERT OR UPDATE OF state, scope_kind, scope_id, capability, claim_complete, node_id OR DELETE ON paperboat.selfhost_installations FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER selfhost_pool_policies_notify_carriers AFTER INSERT OR UPDATE OR DELETE ON paperboat.selfhost_pool_policies FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();

-- +goose Down
-- Forward only.
