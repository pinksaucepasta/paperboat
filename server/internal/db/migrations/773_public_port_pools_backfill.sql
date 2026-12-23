-- +goose Up
-- Data only. Every number has one holder so far, so none can be taken. Every tunnel gets its entry region here.
UPDATE paperboat.tunnel_public_ports c SET owner=CASE WHEN t.owner_team_id IS NULL THEN 'account:'||t.account_id ELSE 'team:'||t.owner_team_id END
FROM paperboat.tunnels t WHERE t.id=c.tunnel_id;
SELECT paperboat.reclaim_public_ports_v1(w.kind,w.id) FROM (SELECT DISTINCT split_part(owner,':',1) AS kind,substring(owner from position(':' in owner)+1) AS id
 FROM paperboat.tunnel_public_ports WHERE owner<>'' ORDER BY 1,2) w;
DELETE FROM paperboat.tunnel_public_ports WHERE pool='';

-- +goose Down
-- Forward only (zero users).
SELECT 1;
