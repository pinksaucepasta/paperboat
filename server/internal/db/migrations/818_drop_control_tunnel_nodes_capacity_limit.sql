-- +goose Up
-- contract-after: 743
-- Nothing reads or writes it since 509 and 510; the deployed server (2026.12.23.3) names its columns.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_tunnel_nodes DROP COLUMN capacity_limit;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION '818 is forward-only: nothing used the column'; END $$;
-- +goose StatementEnd
