-- +goose Up
-- The ports of the tunnels made before 620; its trigger claims every later one.
INSERT INTO paperboat.tunnel_public_ports(port,tunnel_id)
SELECT public_tcp_port,tunnel_id FROM paperboat.tunnel_routes WHERE protocol='tcp' AND desired_state<>'deleted'
ON CONFLICT (port) DO NOTHING;

-- +goose Down
SELECT 1;
