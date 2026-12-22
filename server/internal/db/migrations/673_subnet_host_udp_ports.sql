-- +goose Up
-- A LAN service's ports name UDP ones too: "22,80,8000-8100,53/udp". Validated by 674.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_subnet_hosts
 DROP CONSTRAINT machine_subnet_hosts_ports_check,
 ADD CONSTRAINT machine_subnet_hosts_ports_check CHECK (ports IS NULL OR ports ~ '^[0-9]+(-[0-9]+)?(/udp)?(,[0-9]+(-[0-9]+)?(/udp)?)*$' AND length(ports) <= 1024) NOT VALID;

-- +goose Down
-- Forward only.
