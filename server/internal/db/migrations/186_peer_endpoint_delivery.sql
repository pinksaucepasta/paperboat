-- +goose Up
-- An identity's reported endpoints are delivered on its peer entry. published_endpoints is what peers are given,
-- replaced at most once a minute per identity so a flapping NAT moves no peer more often; a held-back set is published
-- at endpoints_due_at. endpoints_capable marks recipients that sent an endpoints field; only they are given them.
ALTER TABLE paperboat.peer_network_identities
    ADD COLUMN endpoints_capable boolean NOT NULL DEFAULT false,
    ADD COLUMN published_endpoints text[] CHECK (published_endpoints IS NULL OR cardinality(published_endpoints) <= 8),
    ADD COLUMN endpoints_published_at timestamptz,
    ADD COLUMN endpoints_due_at timestamptz;

-- small-table: one row per endpoint; the index holds only identities with a held-back set (none in steady state).
CREATE INDEX peer_network_identities_endpoints_due ON paperboat.peer_network_identities (endpoints_due_at)
    WHERE endpoints_due_at IS NOT NULL;

CREATE TRIGGER peer_network_identities_publish_endpoints
    AFTER UPDATE OF published_endpoints ON paperboat.peer_network_identities
    FOR EACH ROW WHEN (OLD.published_endpoints IS DISTINCT FROM NEW.published_endpoints)
    EXECUTE FUNCTION paperboat.publish_peer_identity();

-- +goose Down
DROP TRIGGER peer_network_identities_publish_endpoints ON paperboat.peer_network_identities;
DROP INDEX paperboat.peer_network_identities_endpoints_due;
ALTER TABLE paperboat.peer_network_identities
    DROP COLUMN endpoints_due_at,
    DROP COLUMN endpoints_published_at,
    DROP COLUMN published_endpoints,
    DROP COLUMN endpoints_capable;
