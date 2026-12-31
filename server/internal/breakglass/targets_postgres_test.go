package breakglass

import (
	"context"
	"strings"
	"testing"
)

// Every column whose name says it holds a ciphertext is sealed again with the new key, or named here with its other key.
func TestEveryCiphertextColumnIsSealedAgain(t *testing.T) {
	covered := map[string]bool{}
	for _, target := range sealedTargets {
		covered[target.table+"."+target.column] = true
	}
	for _, column := range strings.Fields(`
		billing_portal_operations.result_ciphertext control_connector_generations.admission_credential_ciphertext
		recipe_machine_keys.sealed recording_key_grants.sealed recording_keys.sealed_previous
		recording_shares.key_sealed recording_shares.name_sealed recording_shares.secret_sealed
		session_recordings.command_sealed session_recordings.key_sealed session_recordings.name_sealed
		team_inbox_manifest_grants.sealed team_inbox_requests.sealed_manifest
		tunnel_certificate_distribution_actions.sealed_certificate tunnel_certificate_distribution_actions.sealed_private_key
		tunnel_certificate_records.certificate_ciphertext tunnel_certificate_records.private_key_ciphertext
		workspace_domains.certificate_ciphertext workspace_domains.private_key_ciphertext`) {
		covered[column] = true // never written; end-to-end encrypted by people's own keys; or the certificates' own master key
	}
	rows, err := testDB(t).SQL().QueryContext(context.Background(), `SELECT c.table_name||'.'||c.column_name FROM information_schema.columns c JOIN information_schema.tables t USING(table_schema,table_name)
 WHERE c.table_schema='paperboat' AND t.table_type='BASE TABLE' AND c.data_type='bytea' AND c.column_name ~ '(cipher|sealed)' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatal(err)
		}
		if !covered[column] {
			t.Errorf("%s holds a ciphertext: add it to sealedTargets, or name its other key here", column)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
