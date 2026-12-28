package teams

import (
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

func TestPolicyEditsSayEachRule(t *testing.T) {
	before := []byte(`{"groups":{"group:dev":["user:a@example.test"]},"rules":[
 {"src":["group:dev"],"dst":["tag:ci"],"allow":["terminal"]},
 {"src":["*"],"dst":["machine:db"],"deny":["exec"]}]}`)
	after := []byte(`{"groups":{"group:dev":["user:a@example.test","user:b@example.test"]},"rules":[
 {"src":["group:dev"],"dst":["tag:ci"],"allow":["terminal","exec"],"note":"why"},
 {"src":["role:admin"],"dst":["machine:web"],"allow":["private_access"],"ports":[5432]}]}`)
	want := []audit.Change{
		{Field: "rule", Before: "allow group:dev on tag:ci: terminal", After: "allow group:dev on tag:ci: terminal, exec"},
		{Field: "rule", Before: "", After: "allow role:admin on machine:web: private_access, ports 5432"},
		{Field: "rule", Before: "deny * on machine:db: exec", After: ""},
		{Field: "group:dev", Before: "user:a@example.test", After: "user:a@example.test, user:b@example.test"},
	}
	if got := policyEdits(before, after); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	got := policyEdits(before, after)
	targets := hidePeople(got, []policy.Member{{AccountID: "usr_a", Email: "A@example.test"}})
	if got[3].Before != "a member" || got[3].After != "2 members" || !slices.Equal(targets, []audit.Target{{Type: "user", ID: "usr_a"}}) {
		t.Fatalf("people: %+v %+v", got[3], targets)
	}
	if got := policyEdits(after, after); got != nil {
		t.Fatalf("nothing changed: %+v", got)
	}
}
