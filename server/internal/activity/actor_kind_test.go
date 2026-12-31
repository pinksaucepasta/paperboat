package activity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
)

// Events whose actor was a deleted account show as "deleted user", never as Paperboat (system).
func TestActorKindNamesDeletedUsers(t *testing.T) {
	for _, c := range []struct{ actorType, token, want string }{
		{"user", "", "user"}, {"user", "recipe_1", "recipe"}, {"user", "apitok_1", "api_token"}, {"directory", "", "directory"},
		{"agent", "consent_1", "agent"}, {"admin", "", "operator"}, {"deleted_user", "", "deleted_user"}, {"host", "", "machine"}, {"system", "", "system"}, {"", "", "system"},
	} {
		if got := actorKind(c.actorType, c.token); got != c.want {
			t.Fatalf("actorKind(%q,%q) = %q, want %q", c.actorType, c.token, got, c.want)
		}
	}
}

// Of what an operator did, a customer sees that Paperboat did it and the reason they were sent. Nothing of who, from where,
// what exactly, or the operator's own note.
func TestCustomersSeeStaffAsPaperboat(t *testing.T) {
	row := audit.Row{Head: audit.Head{EventType: "team.banned", ResourceType: "team", ResourceID: "team_1", ActorUserID: "operator_1", ActorEmail: "staff@example.test", ActorKind: "admin", Result: "success",
		Targets: `[{"type":"account","id":"usr_other","name":"Other"}]`},
		ActorType: "admin", Reason: "Unpaid invoices", Note: "private note", IP: "203.0.113.9", UserAgent: "staff browser", RequestID: "req_1", Metadata: `{"request_id":"req_1","reason":"private code"}`,
		Changes: `[{"field":"subscriptions","before":null,"after":"keep"}]`}
	raw, err := json.Marshal(view(row, "team:team_1"))
	if err != nil {
		t.Fatal(err)
	}
	seen := string(raw)
	if !strings.Contains(seen, `"actor":{"kind":"operator","id":""}`) || !strings.Contains(seen, "Unpaid invoices") {
		t.Fatalf("customer's event = %s", seen)
	}
	for _, private := range []string{"operator_1", "staff", "203.0.113.9", "req_1", "private", "subscriptions", "usr_other"} {
		if strings.Contains(seen, private) {
			t.Errorf("a customer sees %q in %s", private, seen)
		}
	}
	if raw, err = json.Marshal(OperatorView(row)); err != nil || !strings.Contains(string(raw), "private note") || !strings.Contains(string(raw), "staff@example.test") {
		t.Fatalf("operator's event = %s, %v", raw, err)
	}
}
