package teams

import (
	"errors"
	"strings"
	"testing"
)

func TestActivityMetadataSensitiveFieldsAndBounds(t *testing.T) {
	good := map[string]any{"target_account": "account_a", "active": true, "generation": uint64(4), "capabilities": []string{"files"}}
	if _, err := activityMetadata(good, true); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string]any{
		{"terminal_contents": "private"}, {"filename": "private"}, {"env": "private"},
		{"role": strings.Repeat("x", 513)}, {"role": map[string]any{"secret": "private"}},
		{"capabilities": []any{"files", map[string]any{"secret": "private"}}},
	} {
		if _, err := activityMetadata(bad, true); !errors.Is(err, ErrInvalid) {
			t.Fatalf("unsafe metadata accepted: %v", err)
		}
	}
	// A list comes back from the database as []any; refusing one would drop every detail of the event.
	stored := ProjectActivityMetadata(map[string]any{"client_name": "Agent", "toolsets": []any{"tunnels"}, "gained": []any{"tunnels"}, "lost": []any{}, "hostname": "app.example.test:24567", "previous_hostname": "old.example.test"})
	if len(stored) != 6 {
		t.Fatalf("stored lists: details = %v", stored)
	}
	projected, err := activityMetadata(map[string]any{"role": "viewer", "terminal_contents": "private"}, false)
	if err != nil || len(projected) != 1 || projected["role"] != "viewer" {
		t.Fatal("historical projection leaked or lost safe data")
	}
}
