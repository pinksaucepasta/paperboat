-- +goose Up
-- A change to a machine a team owns woke every member, also those who may not see it; a change to a machine shared with
-- a team missed its owner and admins, who list it without a rule. Who sees a machine: its personal owner; the owner and
-- the admins of each team that owns it or has it shared; whom those teams' policies let use anything on it (1377).
SET LOCAL lock_timeout = '5s';
DROP FUNCTION paperboat.machines_audience_accounts(text[]);
-- +goose StatementBegin
-- told are the teams that hear of the change as a whole: nobody is looked for in them.
CREATE FUNCTION paperboat.machines_audience_accounts(wanted text[], told text[] DEFAULT '{}') RETURNS text[]
    LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN
 RETURN (WITH held AS (
   SELECT own.owner_team_id AS team_id, own.id AS machine_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id <> ALL (told)
   UNION
   SELECT b.team_id, b.resource_id FROM paperboat.team_resource_bindings b
    WHERE b.resource_kind = 'machine' AND b.resource_id = ANY (wanted) AND b.active AND b.team_id <> ALL (told))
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
-- 817's. A team is told as a whole when all its members see one of the machines, and without looking for them:
--  * the machine's own team, for the two topics that also tell who has just lost something: a service that ended is in no
--    rule any more, and peer documents name the team;
--  * when many machines of a large team change at once: a machine costs 1 us per member, 1 s for 100 machines at 9,999
--    members, inside the transaction of the change. The bound is about 0.1 s.
CREATE OR REPLACE FUNCTION paperboat.publish_machines_audience(wanted text[], wanted_topic text) RETURNS void
    LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE
  whole text[];
  others text[];
  audience text[];
BEGIN
  WITH held AS (
    SELECT owner_team_id AS team_id, id AS machine_id, true AS own FROM paperboat.user_machines WHERE id = ANY (wanted) AND owner_team_id IS NOT NULL
    UNION ALL
    SELECT team_id, resource_id, false FROM paperboat.team_resource_bindings WHERE resource_kind = 'machine' AND resource_id = ANY (wanted) AND active),
  teams AS (
    SELECT h.team_id, bool_or(h.own) AND wanted_topic IN ('machine_services', 'peer_network')
      OR count(DISTINCT h.machine_id) * (SELECT count(*) FROM paperboat.team_members m WHERE m.team_id = h.team_id AND m.active) > 100000 AS whole
    FROM held h GROUP BY h.team_id)
  SELECT coalesce(array_agg(t.team_id) FILTER (WHERE t.whole), '{}'), coalesce(array_agg(t.team_id) FILTER (WHERE NOT t.whole), '{}')
  INTO whole, others FROM teams t;
  audience := paperboat.machines_audience_accounts(wanted, whole);
  whole := whole || ARRAY(SELECT t FROM unnest(others) t WHERE NOT EXISTS (
    SELECT account_id FROM paperboat.team_members WHERE team_id = t AND active EXCEPT SELECT unnest(audience)));
  IF cardinality(whole) > 0 THEN
    audience := ARRAY(SELECT unnest(audience) EXCEPT SELECT account_id FROM paperboat.team_members WHERE team_id = ANY (whole) AND active);
    PERFORM paperboat.publish_team_topics(whole, ARRAY[wanted_topic]);
  END IF;
  PERFORM paperboat.publish_account_topic(audience, wanted_topic);
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
SELECT 1;
