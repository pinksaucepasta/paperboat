-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Who turned a role off last, '<scope kind>:<scope id>': while the node drains, that workspace's work goes on until the drain ends.
-- One that turned it off earlier has left already and does not come back with the drain.
ALTER TABLE paperboat.selfhost_servers ADD COLUMN tunnels_last text NOT NULL DEFAULT '', ADD COLUMN relay_last text NOT NULL DEFAULT '';

CREATE OR REPLACE VIEW paperboat.selfhost_node_scopes AS
SELECT i.id AS installation_id,i.node_id,i.server_id,i.capability,i.scope_kind,i.scope_id,true AS owner,
 coalesce(CASE i.capability WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END,true)
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=i.scope_kind||':'||i.scope_id) AS uses
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id WHERE i.scope_kind<>'global'
UNION ALL
SELECT i.id,i.node_id,i.server_id,i.capability,a.scope_kind,a.scope_id,false,
 CASE i.capability WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=a.scope_kind||':'||a.scope_id)
FROM paperboat.selfhost_server_accounts a JOIN paperboat.selfhost_servers v ON v.server_id=a.server_id
JOIN paperboat.selfhost_installations i ON i.server_id=a.server_id AND i.scope_kind<>'global'
JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id;

-- +goose StatementBegin
-- An account or team that is deleted leaves the servers of others as one that stops using them does. A role that nobody else needs
-- stops at once: nobody is left whose work could go on.
CREATE FUNCTION paperboat.selfhost_leave_all_v1(wanted_kind text, wanted_id text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 share record;
 role text;
BEGIN
 FOR share IN DELETE FROM paperboat.selfhost_server_accounts WHERE scope_kind=wanted_kind AND scope_id=wanted_id RETURNING server_id LOOP
  FOREACH role IN ARRAY ARRAY['tunnel','relay'] LOOP
   PERFORM paperboat.selfhost_leave_v1(share.server_id,role,wanted_kind,wanted_id,interval '0');
   UPDATE paperboat.control_tunnel_nodes n SET state='draining',ready=false,drain_deadline=now(),version=version+1,updated_at=now()
    FROM paperboat.selfhost_installations i JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id
    WHERE i.server_id=share.server_id AND i.capability=role AND i.state='active' AND n.id=i.node_id AND n.state<>'retired' AND n.drain_deadline IS NULL
     AND NOT CASE role WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END
     AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_server_accounts a WHERE a.server_id=v.server_id AND CASE role WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END);
  END LOOP;
 END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
