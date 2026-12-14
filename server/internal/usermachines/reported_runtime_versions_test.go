package usermachines

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// The machine detail shows what the runtime last reported: its version, protocol and capability version (each only
// once reported); before any report it shows what pairing recorded.
func TestReportedRuntimeVersions(t *testing.T) {
	paired := json.RawMessage(`{"pb":"2026.12.1.1"}`)
	for name, test := range map[string]struct {
		row  dbsqlc.UserMachine
		want string
	}{
		"not reported": {dbsqlc.UserMachine{RuntimeVersions: paired}, `{"pb":"2026.12.1.1"}`},
		"version only": {dbsqlc.UserMachine{RuntimeVersions: paired, ReporterVersion: sql.NullString{String: "2026.12.14.1", Valid: true}}, `{"pb":"2026.12.14.1"}`},
		"all": {dbsqlc.UserMachine{RuntimeVersions: paired, ReporterVersion: sql.NullString{String: "2026.12.14.1", Valid: true},
			ReporterProtocolVersion: sql.NullInt32{Int32: 1, Valid: true}, ReporterCapabilityVersion: sql.NullInt32{Int32: 2, Valid: true}},
			`{"capability":"2","pb":"2026.12.14.1","protocol":"1"}`},
	} {
		if got := string(reportedRuntimeVersions(test.row)); got != test.want {
			t.Errorf("%s: runtime_versions = %s, want %s", name, got, test.want)
		}
	}
}
