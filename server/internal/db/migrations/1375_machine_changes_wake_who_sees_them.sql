-- +goose Up
-- A change to a machine a team owns woke every member, also those who may not see it; a change to a machine shared with
-- a team missed its owner and admins, who list it without a rule. Who sees a machine: its personal owner; the owner and
-- the admins of each team that owns it or has it shared; whom those teams' policies let use anything on it (1377).
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machines_audience_accounts(wanted text[]) RETURNS text[]
    LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN
 RETURN (WITH held AS (
   SELECT own.owner_team_id AS team_id, own.id AS machine_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id IS NOT NULL
   UNION
   SELECT b.team_id, b.resource_id FROM paperboat.team_resource_bindings b WHERE b.resource_kind = 'machine' AND b.resource_id = ANY (wanted) AND b.active)
  SELECT coalesce(array_agg(DISTINCT audience.account_id), '{}'::text[]) FROM (
   SELECT own.user_id AS account_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id IS NULL
   UNION
   SELECT member.account_id FROM paperboat.teams t JOIN paperboat.team_members member ON member.team_id = t.team_id AND member.active
    WHERE t.team_id IN (SELECT team_id FROM held) AND (t.owner_account = member.account_id OR member.role = 'admin')
   UNION
   SELECT allowed.account_id FROM held CROSS JOIN LATERAL paperboat.workspace_policy_audience(held.team_id, held.machine_id) AS allowed(account_id)
  ) audience);
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
-- 817's: the machine's own team is told as a whole only when all its members see the machine, or for the two topics that
-- also tell who has just lost something: a service that ended is in no rule any more, and peer documents name the team.
CREATE OR REPLACE FUNCTION paperboat.publish_machines_audience(wanted text[], wanted_topic text) RETURNS void
    LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE
  whole text[] := ARRAY(SELECT DISTINCT owner_team_id FROM paperboat.user_machines
    WHERE id = ANY (wanted) AND owner_team_id IS NOT NULL AND wanted_topic IN ('machine_services', 'peer_network'));
  sharing text[] := ARRAY(SELECT team_id FROM paperboat.team_resource_bindings
     WHERE resource_kind = 'machine' AND resource_id = ANY (wanted) AND active AND team_id <> ALL (whole)
    UNION SELECT owner_team_id FROM paperboat.user_machines WHERE id = ANY (wanted) AND owner_team_id <> ALL (whole));
  rest text[] := wanted; -- the machines whose audience is not just their own team
  audience text[];
BEGIN
  IF cardinality(whole) > 0 THEN
    rest := ARRAY(SELECT id FROM paperboat.user_machines WHERE id = ANY (wanted) AND owner_team_id IS NULL
      UNION SELECT resource_id FROM paperboat.team_resource_bindings
       WHERE resource_kind = 'machine' AND resource_id = ANY (wanted) AND active AND team_id = ANY (sharing));
  END IF;
  IF cardinality(rest) > 0 THEN
    audience := paperboat.machines_audience_accounts(rest);
    IF cardinality(sharing) > 0 THEN
      whole := whole || ARRAY(SELECT t FROM unnest(sharing) t WHERE NOT EXISTS (
        SELECT account_id FROM paperboat.team_members WHERE team_id = t AND active EXCEPT SELECT unnest(audience)));
    END IF;
    IF cardinality(whole) > 0 THEN
      audience := ARRAY(SELECT unnest(audience) EXCEPT SELECT account_id FROM paperboat.team_members WHERE team_id = ANY (whole) AND active);
    END IF;
    PERFORM paperboat.publish_account_topic(audience, wanted_topic);
  END IF;
  IF cardinality(whole) > 0 THEN
    PERFORM paperboat.publish_team_topics(whole, ARRAY[wanted_topic]);
  END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
SELECT 1;
