-- +goose Up
-- Team-touching writes serialize on one table lock. LOCK TABLE takes no snapshot, so the snapshot is taken after the
-- lock is granted; an advisory lock taken as the first SELECT of a SERIALIZABLE transaction takes it before waiting,
-- and the waiters then fail with 40001.
CREATE TABLE paperboat.team_write_fence ();

-- +goose Down
DROP TABLE paperboat.team_write_fence;
