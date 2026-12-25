-- +goose Up
UPDATE paperboat.teams t SET created_at=m.joined FROM (SELECT team_id,min(joined_at) AS joined FROM paperboat.team_members GROUP BY 1) m
 WHERE m.team_id=t.team_id AND m.joined<t.created_at;

-- +goose Down
SELECT 1;
