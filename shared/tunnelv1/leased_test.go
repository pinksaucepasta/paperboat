package tunnelv1

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

// Every field of a temporary tunnel survives the wire, except the operation id that is not part of it.
func TestLeasedRoundTrip(t *testing.T) {
	now, viewers := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), 2
	want := Leased{ID: "a", Name: "b", AccountID: "c", ActorID: "d", OwnerMachineID: "e", OwnerSessionID: "f", OwnerSessionKind: "foreground",
		Target: Target{Scheme: "http", Address: "127.0.0.1:1", HostHeader: "g"}, AccessMode: "team", Endpoint: "https://h.example.test", EndpointState: "ready",
		LeaseDeadline: now, UserDeadline: &now, State: "ready", AllocationState: "ready", EdgeState: "ready", OriginState: "unknown", CreatedAt: now,
		LastRenewedAt: now, Domains: []Domain{{ID: "i"}}, RouteID: "j", EffectiveAccess: "team", UpgradeURL: "k", AllowedViewers: &viewers,
		AttachedTeamIDs: []string{"l"}, Permanent: true, Generation: 3, ETag: `"m"`}
	for v, i := reflect.ValueOf(want), 0; i < v.NumField(); i++ {
		if name := v.Type().Field(i).Name; v.Field(i).IsZero() && name != "CreateOperationID" {
			t.Fatalf("the fixture leaves %s out", name)
		}
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got Leased
	if err = json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v (%v)\nwant %+v", got, err, want)
	}
	if err = json.Unmarshal([]byte(`{"schema":"`+Schema+`","kind":"tunnel","id":"a"}`), &got); !errors.Is(err, ErrNotLeased) {
		t.Fatalf("a lasting tunnel read as a temporary one: %v", err)
	}
}
