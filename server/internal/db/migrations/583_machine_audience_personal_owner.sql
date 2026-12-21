-- +goose Up
-- A team machine keeps the user_id of the account that enrolled it, and machines_audience_accounts counted that
-- user_id for every machine: an account removed from a team kept getting account-topic bumps (inventory, previews,
-- machine services, peer network) for the team's machines, which told it when the team was active. machine_audience
-- (machine topics, migration 128) did the same to every machine of the enroller. The owning account and its machines
-- are now the audience only of its personal machines; a team machine's audience is itself, the team's active members
-- (and their machines) and the policy audience, as before. Function bodies only: no trigger, table or data changes.
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machines_audience_accounts(wanted text[]) RETURNS text[]
    LANGUAGE sql STABLE AS $$
 SELECT coalesce(array_agg(DISTINCT audience.account_id), '{}'::text[]) FROM (
  SELECT own.user_id AS account_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id IS NULL
  UNION
  SELECT member.account_id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   WHERE own.id = ANY (wanted) AND own.owner_team_id IS NOT NULL
  UNION
  SELECT allowed.account_id FROM paperboat.team_resource_bindings b
   CROSS JOIN LATERAL paperboat.workspace_policy_audience(b.team_id, b.resource_id) AS allowed(account_id)
   WHERE b.resource_kind = 'machine' AND b.resource_id = ANY (wanted) AND b.active
 ) audience
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_audience(wanted_machine text) RETURNS text[]
    LANGUAGE sql STABLE AS $$
 SELECT coalesce(array_agg(DISTINCT audience.id), '{}'::text[]) FROM (
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.user_machines peer ON peer.user_id = own.user_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine AND (own.owner_team_id IS NULL OR peer.id = own.id)
  UNION
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   JOIN paperboat.user_machines peer ON peer.user_id = member.account_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine AND own.owner_team_id IS NOT NULL
  UNION
  SELECT peer.id FROM paperboat.team_resource_bindings b
   JOIN paperboat.team_members member ON member.team_id = b.team_id AND member.active
   JOIN paperboat.user_machines peer ON peer.user_id = member.account_id AND peer.deleted_at IS NULL
   WHERE b.resource_kind = 'machine' AND b.resource_id = wanted_machine AND b.active
    AND EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) cap
      WHERE NOT isempty(paperboat.workspace_policy_ports(member.account_id, b.team_id, wanted_machine, cap)))
 ) audience
$$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machines_audience_accounts(wanted text[]) RETURNS text[]
    LANGUAGE sql STABLE AS $$
 SELECT coalesce(array_agg(DISTINCT audience.account_id), '{}'::text[]) FROM (
  SELECT own.user_id AS account_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted)
  UNION
  SELECT member.account_id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   WHERE own.id = ANY (wanted) AND own.owner_team_id IS NOT NULL
  UNION
  SELECT allowed.account_id FROM paperboat.team_resource_bindings b
   CROSS JOIN LATERAL paperboat.workspace_policy_audience(b.team_id, b.resource_id) AS allowed(account_id)
   WHERE b.resource_kind = 'machine' AND b.resource_id = ANY (wanted) AND b.active
 ) audience
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_audience(wanted_machine text) RETURNS text[]
    LANGUAGE sql STABLE AS $$
 SELECT coalesce(array_agg(DISTINCT audience.id), '{}'::text[]) FROM (
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.user_machines peer ON peer.user_id = own.user_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine
  UNION
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   JOIN paperboat.user_machines peer ON peer.user_id = member.account_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine AND own.owner_team_id IS NOT NULL
  UNION
  SELECT peer.id FROM paperboat.team_resource_bindings b
   JOIN paperboat.team_members member ON member.team_id = b.team_id AND member.active
   JOIN paperboat.user_machines peer ON peer.user_id = member.account_id AND peer.deleted_at IS NULL
   WHERE b.resource_kind = 'machine' AND b.resource_id = wanted_machine AND b.active
    AND EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) cap
      WHERE NOT isempty(paperboat.workspace_policy_ports(member.account_id, b.team_id, wanted_machine, cap)))
 ) audience
$$;
-- +goose StatementEnd
