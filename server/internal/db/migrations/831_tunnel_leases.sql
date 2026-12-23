-- +goose Up
-- A temporary tunnel is a tunnel with a lease: its row in tunnels, its one route in tunnel_routes, and this row, which
-- says who keeps it alive and until when. The owner renews every few seconds, so a renewal writes this row only: no
-- generation, no trigger, no other table. end_reason is set together with tunnels.deleted_at.
-- converted_at: the tunnel was made lasting; the lease only keeps the temporary route next to the lasting one until every
-- edge serves that, and serves_until then bounds streams still open on it. converted_xid is that transaction.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TABLE paperboat.tunnel_leases (
    -- Deferred: the lease is written before its tunnel, whose address check needs to know what kind of owner it has.
    tunnel_id text PRIMARY KEY REFERENCES paperboat.tunnels(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    owner_machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    owner_session_id text NOT NULL,
    owner_session_kind text NOT NULL CHECK (owner_session_kind IN ('local_lease', 'foreground', 'lazy_runtime')),
    lease_deadline timestamptz NOT NULL,
    last_renewed_at timestamptz NOT NULL DEFAULT now(),
    allocation_state text NOT NULL DEFAULT 'pending' CHECK (allocation_state IN ('pending', 'ready', 'failed', 'released')),
    edge_state text NOT NULL DEFAULT 'pending' CHECK (edge_state IN ('pending', 'ready', 'degraded', 'down', 'released')),
    origin_state text NOT NULL DEFAULT 'unknown' CHECK (origin_state IN ('unknown', 'ready', 'degraded', 'down')),
    ready_at timestamptz,
    end_reason text CHECK (end_reason IN ('stopped', 'expired', 'owner_lost', 'failed')),
    converted_at timestamptz,
    converted_xid bigint,
    serves_until timestamptz,
    CHECK ((converted_at IS NULL) = (converted_xid IS NULL)),
    CHECK (converted_at IS NULL OR end_reason IS NULL),
    CHECK (serves_until IS NULL OR converted_at IS NOT NULL)
);
-- small-table
CREATE INDEX tunnel_leases_owner ON paperboat.tunnel_leases (owner_machine_id, owner_session_id) WHERE end_reason IS NULL;
CREATE INDEX tunnel_leases_deadline ON paperboat.tunnel_leases (lease_deadline) WHERE end_reason IS NULL AND converted_at IS NULL;
CREATE INDEX tunnel_leases_renewed ON paperboat.tunnel_leases (last_renewed_at) WHERE end_reason IS NULL AND converted_at IS NULL;
CREATE INDEX tunnel_leases_converted ON paperboat.tunnel_leases (tunnel_id) WHERE converted_at IS NOT NULL;
-- Deleting a machine finds its leases, ended ones too.
CREATE INDEX tunnel_leases_machine ON paperboat.tunnel_leases (owner_machine_id);

-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_lease_owner_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'the owner of a tunnel lease is immutable' USING ERRCODE = '23514';
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnel_lease_owner_immutable BEFORE UPDATE OF tunnel_id, owner_machine_id, owner_session_id, owner_session_kind ON paperboat.tunnel_leases
FOR EACH ROW WHEN ((OLD.tunnel_id, OLD.owner_machine_id, OLD.owner_session_id, OLD.owner_session_kind)
 IS DISTINCT FROM (NEW.tunnel_id, NEW.owner_machine_id, NEW.owner_session_id, NEW.owner_session_kind))
EXECUTE FUNCTION paperboat.tunnel_lease_owner_immutable();

-- The machine's tunnel list changed. Later changes are the tunnel's own (tunnels_publish_update).
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_leased_tunnel() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.publish_machine_topic(ARRAY[NEW.owner_machine_id], 'tunnels');
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnel_leases_publish_insert AFTER INSERT ON paperboat.tunnel_leases
FOR EACH ROW EXECUTE FUNCTION paperboat.publish_leased_tunnel();

-- +goose Down
-- Forward only.
SELECT 1;
