-- +goose Up
-- A public port number belongs to one tunnel for TCP and UDP together, also while only one of them is in use, and is
-- free again when neither is. The primary key decides a race between two tunnels.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
CREATE TABLE paperboat.tunnel_public_ports (
    port integer PRIMARY KEY CHECK (port BETWEEN 1024 AND 65535),
    tunnel_id text NOT NULL REFERENCES paperboat.tunnels(id) ON DELETE CASCADE
);
CREATE INDEX tunnel_public_ports_tunnel_id ON paperboat.tunnel_public_ports(tunnel_id);

-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_public_port_claim_v1() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 holder text;
BEGIN
 IF TG_OP <> 'DELETE' AND NEW.protocol IN ('tcp','udp') AND NEW.desired_state <> 'deleted' THEN
  -- The update takes the row's lock, so a release of the other protocol at the same time waits or is waited for.
  INSERT INTO paperboat.tunnel_public_ports AS claim(port,tunnel_id) VALUES (NEW.public_tcp_port,NEW.tunnel_id)
  ON CONFLICT (port) DO UPDATE SET port=claim.port RETURNING claim.tunnel_id INTO holder;
  IF holder <> NEW.tunnel_id THEN
   RAISE EXCEPTION 'public port % belongs to another tunnel', NEW.public_tcp_port
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
 END IF;
 IF TG_OP <> 'INSERT' AND OLD.protocol IN ('tcp','udp') AND OLD.desired_state <> 'deleted' THEN
  -- Two statements: the second one's snapshot is taken after the lock, so it sees a route committed meanwhile.
  PERFORM 1 FROM paperboat.tunnel_public_ports WHERE port=OLD.public_tcp_port FOR UPDATE;
  DELETE FROM paperboat.tunnel_public_ports claim WHERE claim.port=OLD.public_tcp_port AND claim.tunnel_id=OLD.tunnel_id
   AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=OLD.tunnel_id AND r.public_tcp_port=OLD.public_tcp_port
    AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER tunnel_public_port_claim AFTER INSERT OR DELETE OR UPDATE OF tunnel_id,protocol,public_tcp_port,desired_state
ON paperboat.tunnel_routes FOR EACH ROW EXECUTE FUNCTION paperboat.tunnel_public_port_claim_v1();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
