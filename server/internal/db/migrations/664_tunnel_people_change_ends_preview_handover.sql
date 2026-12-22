-- +goose Up
-- The list of people or the IP rules changed (660).
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER viewer_policy_ends_preview_handover AFTER INSERT OR UPDATE OR DELETE ON paperboat.browser_viewer_policies
    FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER ip_rules_end_preview_handover AFTER INSERT OR UPDATE OR DELETE ON paperboat.access_ip_rules
    FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER ip_rules_end_preview_handover ON paperboat.access_ip_rules;
DROP TRIGGER viewer_policy_ends_preview_handover ON paperboat.browser_viewer_policies;
