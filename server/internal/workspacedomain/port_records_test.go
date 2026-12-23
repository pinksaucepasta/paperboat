package workspacedomain

import (
	"database/sql"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// A TCP or UDP name points at its tunnel's region, once however many tunnels share it. Until that record exists the
// domain's wildcard answers for the name, which is a missing record, not a wrong one.
func TestPortNamesHaveTheirOwnRecord(t *testing.T) {
	managed := []string{"domains.tunnels.example.test"}
	uses := []Use{
		{Hostname: "app.acme.test"},
		{Hostname: "db.acme.test", portHost: "eu.tunnels.example.test"},
		{Hostname: "db.acme.test", portHost: "us.tunnels.example.test"},
	}
	records := portRecords(uses)
	if len(records) != 1 || records[0].Name != "db.acme.test" || records[0].Type != "CNAME" || records[0].Value != "eu.tunnels.example.test" {
		t.Fatalf("records = %+v", records)
	}

	row := dbsqlc.WorkspaceDomain{Hostname: "acme.test", DnsLastCheckedAt: sql.NullTime{Time: time.Now(), Valid: true}}
	records = append([]Record{{Name: "*.acme.test", Type: "CNAME", Value: managed[0], Purpose: "routing", Required: true}}, records...)
	for answer, want := range map[string]string{"domains.tunnels.example.test": RecordMissing, "eu.tunnels.example.test": RecordVerified,
		"old.host.test": RecordWrongAddress, observedNone: RecordMissing} {
		applyStatus(row, records, []string{"*.acme.test CNAME " + managed[0], "db.acme.test CNAME " + answer})
		if records[1].Status != want {
			t.Errorf("DNS answers %s: %s, want %s", answer, records[1].Status, want)
		}
	}
}
