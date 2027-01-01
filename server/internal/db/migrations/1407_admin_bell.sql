-- +goose Up
-- small-table: announcements (a handful per account). An admin's own notices of the admin panel: a new audience,
-- 'admin', with the operator's id as its value.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.announcements DROP CONSTRAINT announcements_audience_kind_check;
ALTER TABLE paperboat.announcements ADD CONSTRAINT announcements_audience_kind_check
    CHECK (audience_kind IN ('all', 'plan', 'team', 'user', 'operators', 'admin')) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
DELETE FROM paperboat.announcements WHERE audience_kind = 'admin';
ALTER TABLE paperboat.announcements DROP CONSTRAINT announcements_audience_kind_check;
ALTER TABLE paperboat.announcements ADD CONSTRAINT announcements_audience_kind_check
    CHECK (audience_kind IN ('all', 'plan', 'team', 'user', 'operators')) NOT VALID;
