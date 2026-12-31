-- +goose Up
-- Held directory invitations stored with expires_at 'infinity', which no reader can scan, get the normal invitation
-- lifetime; every directory reconcile renews it.
UPDATE paperboat.team_invitations SET expires_at=now()+interval '30 days'
WHERE expires_at='infinity' AND directory_user_id IS NOT NULL;

-- +goose Down
-- Renewed expiries stay; the directory reconcile owns them.
