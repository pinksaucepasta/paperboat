-- +goose Up
-- small-table: test teams only. What was the SSO add-on, alone or with SCIM, is the SAML add-on; SCIM needs none.
UPDATE paperboat.billing_workspaces SET addon=CASE WHEN addon='scim' THEN NULL ELSE 'saml' END WHERE addon IN ('sso','scim','sso_scim');
UPDATE paperboat.billing_workspace_grants SET kind='saml' WHERE kind='sso';
DELETE FROM paperboat.billing_workspace_grants WHERE kind='scim';
UPDATE paperboat.billing_products SET active=false WHERE catalog_type='team_addon' AND code !~ '^addon-saml-';

-- +goose Down
SELECT 1;
