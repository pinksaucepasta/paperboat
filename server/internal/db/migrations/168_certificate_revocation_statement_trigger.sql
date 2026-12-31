-- +goose Up
-- The revocation trigger runs once per statement over its transition table: one bump per account however many rows.
-- Per row, one statement updates the same generation row thousands of times, which is quadratic.
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_peer_certificate_revocations() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT DISTINCT user_id FROM new_revocations), 'peer_network');
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER peer_endpoint_certificate_revocations_publish ON paperboat.peer_endpoint_certificate_revocations;
CREATE TRIGGER peer_endpoint_certificate_revocations_publish
    AFTER INSERT ON paperboat.peer_endpoint_certificate_revocations
    REFERENCING NEW TABLE AS new_revocations
    FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_certificate_revocations();

-- +goose Down
DROP TRIGGER peer_endpoint_certificate_revocations_publish ON paperboat.peer_endpoint_certificate_revocations;
CREATE TRIGGER peer_endpoint_certificate_revocations_publish
    AFTER INSERT ON paperboat.peer_endpoint_certificate_revocations
    FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_certificate_revocation();
DROP FUNCTION paperboat.publish_peer_certificate_revocations();
