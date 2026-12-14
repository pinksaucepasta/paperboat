package datacarrier

import (
	"errors"
	"testing"
	"time"
)

func TestTRK35StaleSessionAndProcessCloseCannotRemoveReplacement(t *testing.T) {
	now := time.Date(2026, time.August, 31, 12, 0, 0, 0, time.UTC)
	old := testExpectedAdmissionForRegistry(now.Add(time.Hour))
	registry, err := NewExpectedAdmissionRegistry(ExpectedAdmissionRegistryConfig{
		NodeID: old.EdgeNodeID, ProcessEpoch: old.EdgeProcessEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Upsert(old, now); err != nil {
		t.Fatal(err)
	}

	// A reconnect can replace both the authenticated carrier session and its
	// process fence while retaining the operation/route key. A delayed close
	// from any old incarnation must be unable to remove the replacement.
	replacement := old
	replacement.OwnerSessionID = "owner_session_2"
	replacement.Identity.SessionID = "session_2"
	replacement.Identity.ProcessGeneration = 2
	replacement.Identity.Generation = 2
	replacement.LeaseGeneration = 2
	replacement.ConfigGeneration = 2
	replacement.RouteRevision = 2
	replacement.AttachmentGeneration = 2
	replacement.ExpiresAt = now.Add(2 * time.Hour)
	if err := registry.Upsert(replacement, now); err != nil {
		t.Fatal(err)
	}

	for name, stale := range map[string]ExpectedAdmission{
		"old session and process": old,
		"old session": func() ExpectedAdmission {
			value := replacement
			value.Identity.SessionID = old.Identity.SessionID
			return value
		}(),
		"old process": func() ExpectedAdmission {
			value := replacement
			value.Identity.ProcessGeneration = old.Identity.ProcessGeneration
			return value
		}(),
		"old generations": func() ExpectedAdmission {
			value := replacement
			value.Identity = old.Identity
			value.LeaseGeneration = old.LeaseGeneration
			value.ConfigGeneration = old.ConfigGeneration
			value.RouteRevision = old.RouteRevision
			value.AttachmentGeneration = old.AttachmentGeneration
			return value
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			if err := registry.Remove(stale); !errors.Is(err, ErrAdmissionConflict) {
				t.Fatalf("stale close error = %v, want ErrAdmissionConflict", err)
			}
			got := registry.Snapshot()
			if len(got) != 1 || got[0].Identity != replacement.Identity || got[0].AttachmentGeneration != replacement.AttachmentGeneration {
				t.Fatalf("stale close changed replacement: %+v", got)
			}
		})
	}
	if err := registry.Remove(replacement); err != nil {
		t.Fatalf("replacement close error = %v", err)
	}
	if err := registry.Remove(replacement); err != nil {
		t.Fatalf("idempotent replacement close error = %v", err)
	}
	if got := registry.Snapshot(); len(got) != 0 {
		t.Fatalf("replacement remained after exact close: %+v", got)
	}
}
