-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Active team members allowed to act on a team, shared by team notices and mail.
-- +goose StatementBegin
CREATE FUNCTION paperboat.team_member_ids_with_permission(wanted_team text, permission text) RETURNS SETOF text
    LANGUAGE sql STABLE AS $$
SELECT t.owner_account
FROM paperboat.teams t
JOIN paperboat.users u ON u.id=t.owner_account AND u.status='active'
WHERE t.team_id=wanted_team AND t.deleted_at IS NULL
  AND paperboat.team_role_allows('owner', permission)
UNION
SELECT m.account_id
FROM paperboat.teams t
JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.active AND m.account_id<>t.owner_account
JOIN paperboat.users u ON u.id=m.account_id AND u.status='active'
WHERE t.team_id=wanted_team AND t.deleted_at IS NULL
  AND paperboat.team_role_allows(m.role, permission)
ORDER BY 1
$$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP FUNCTION paperboat.team_member_ids_with_permission(text, text);
