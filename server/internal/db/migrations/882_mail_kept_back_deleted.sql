-- +goose Up
-- Mail that was kept back is never sent: neither what is recorded nor what is still queued. An invitation's
-- latest_mail_id is cleared with its mail.
DELETE FROM paperboat.transactional_mail_outbox WHERE state IN ('recorded','queued');

-- +goose Down
SELECT 1;
