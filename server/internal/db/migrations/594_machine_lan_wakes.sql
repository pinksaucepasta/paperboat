-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Wake-on-LAN requests waiting for the publishing machine: at most one per service (a repeat refreshes it). The
-- machine takes them from GET /v1/runtime-lan-requests when its lan_requests topic moves; a request older than ten
-- minutes is dropped instead of sent.
CREATE TABLE paperboat.machine_lan_wakes (
    service_id text PRIMARY KEY REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE,
    machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    requested_by text NOT NULL,
    requested_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX machine_lan_wakes_machine ON paperboat.machine_lan_wakes(machine_id);

-- +goose Down
-- Forward only.
