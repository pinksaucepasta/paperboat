-- +goose Up
-- network is which network of its machine a host or subnet service is in (cli lan_network.go: by the router's card), NULL
-- until the machine says it: a laptop that moves to a place with the same addresses reaches nothing there under the names
-- of another. elsewhere is that the machine is not in that network now. An app on a device (host_port) has the values of
-- what it stands on.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names
 ADD COLUMN network text,
 ADD COLUMN elsewhere boolean NOT NULL DEFAULT false;

-- +goose Down
-- Forward only.
