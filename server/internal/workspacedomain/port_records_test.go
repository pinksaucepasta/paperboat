package workspacedomain

import (
	"database/sql"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// A TCP or UDP name points at its tunnel's own address, once however many tunnels share it. Until that record exists the
// domain's wildcard answers for the name, which is a missing record, not a wrong one.
func TestPortNamesHaveTheirOwnRecord(t *testing.T) {
	service := &Service{cfg: Config{RoutingBase: "tunnels.example.test"}}
	managed := []string{"domains.tunnels.example.test"}
	uses := []Use{
		{Hostname: "app.acme.test"},
		{Hostname: "db.acme.test", portEndpoint: "https://one.tunnels.example.test"},
		{Hostname: "db.acme.test", portEndpoint: "https://two.tunnels.example.test"},
	}
	records, err := service.portRecords(managed, uses)
	if err != nil || len(records) != 1 || records[0].Name != "db.acme.test" || records[0].Type != "CNAME" || records[0].Value != "one.tunnels.example.test" {
		t.Fatalf("records = %+v, %v", records, err)
	}
	if own, err := service.portRecords([]string{"192.0.2.1"}, uses); err != nil || len(own) != 0 {
		t.Fatalf("self-hosted records = %+v, %v", own, err)
	}

	row := dbsqlc.WorkspaceDomain{Hostname: "acme.test", DnsLastCheckedAt: sql.NullTime{Time: time.Now(), Valid: true}}
	records = append([]Record{{Name: "*.acme.test", Type: "CNAME", Value: managed[0], Purpose: "routing", Required: true}}, records...)
	for answer, want := range map[string]string{"domains.tunnels.example.test": RecordMissing, "one.tunnels.example.test": RecordVerified,
		"old.host.test": RecordWrongAddress, observedNone: RecordMissing} {
		applyStatus(row, records, []string{"*.acme.test CNAME " + managed[0], "db.acme.test CNAME " + answer})
		if records[1].Status != want {
			t.Errorf("DNS answers %s: %s, want %s", answer, records[1].Status, want)
		}
	}
}
