-- +goose Up
-- A LAN service's ports name UDP ones too: "22,80,8000-8100,53/udp". Validated by 672.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names
 DROP CONSTRAINT machine_port_names_ports_check,
 ADD CONSTRAINT machine_port_names_ports_check CHECK (ports IS NULL OR ports ~ '^[0-9]+(-[0-9]+)?(/udp)?(,[0-9]+(-[0-9]+)?(/udp)?)*$' AND length(ports) <= 1024) NOT VALID;

-- +goose Down
-- Forward only.
