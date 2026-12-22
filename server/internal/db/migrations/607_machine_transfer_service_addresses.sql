-- +goose Up
-- A machine that moves to another workspace takes addresses of that workspace for its published hosts: its old ones may
-- already belong to another machine there.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
-- +goose StatementBegin
CREATE FUNCTION paperboat.move_service_addresses() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 UPDATE machine_port_names p SET address = a.address
  FROM (SELECT o.id, row_number() OVER (ORDER BY o.id) AS n FROM machine_port_names o WHERE o.machine_id = NEW.id AND o.kind = 'host') o
  JOIN take_service_addresses(NEW.id, (SELECT count(*) FROM machine_port_names WHERE machine_id = NEW.id AND kind = 'host')::integer) a ON a.n = o.n
  WHERE p.id = o.id;
 UPDATE machine_subnet_hosts h SET address = a.address
  FROM (SELECT s.service_id, s.ip, row_number() OVER (ORDER BY s.service_id, s.ip) AS n FROM machine_subnet_hosts s
    JOIN machine_port_names p ON p.id = s.service_id WHERE p.machine_id = NEW.id) o
  JOIN take_service_addresses(NEW.id, (SELECT count(*) FROM machine_subnet_hosts s JOIN machine_port_names p ON p.id = s.service_id
    WHERE p.machine_id = NEW.id)::integer) a ON a.n = o.n
  WHERE h.service_id = o.service_id AND h.ip = o.ip;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_move_service_addresses AFTER UPDATE OF owner_team_id, user_id ON paperboat.user_machines
    FOR EACH ROW WHEN (OLD.owner_team_id IS DISTINCT FROM NEW.owner_team_id OR OLD.user_id <> NEW.user_id) EXECUTE FUNCTION paperboat.move_service_addresses();

-- +goose Down
-- Forward only.
