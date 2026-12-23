-- +goose Up
-- Data only: tunnels with a name on their owner's domain, and those on own edges, claim their numbers in every region. Until 772 a number
-- had one holder in all, so none can be taken.
SELECT paperboat.move_public_ports_v1(t.id,CASE WHEN t.owner_team_id IS NULL THEN 'account:'||t.account_id ELSE 'team:'||t.owner_team_id END,paperboat.tunnel_port_pools_v1(t.id))
FROM paperboat.tunnels t WHERE EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=t.id AND c.released_at IS NULL)
 AND paperboat.tunnel_every_region_v1(t.id) ORDER BY t.id;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
