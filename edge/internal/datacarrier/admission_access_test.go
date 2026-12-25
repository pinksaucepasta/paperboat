package datacarrier

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRemovedRuntimeAdmissionRefusesItsStreams(t *testing.T) {
	now := time.Now().UTC()
	admission := testExpectedAdmissionForRegistry(now.Add(time.Hour))
	registry, err := NewExpectedAdmissionRegistry(ExpectedAdmissionRegistryConfig{NodeID: admission.EdgeNodeID, ProcessEpoch: admission.EdgeProcessEpoch})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	if err := registry.Replace([]ExpectedAdmission{admission}, now); err != nil {
		t.Fatal(err)
	}
	open := streamOpenForIdentity(admission.Identity, admission.RouteID, "request_access")
	if err := registry.AuthorizeStream(context.Background(), admission.Identity, open); err != nil {
		t.Fatalf("admitted stream: %v", err)
	}
	if err := registry.Remove(admission); err != nil {
		t.Fatal(err)
	}
	if err := registry.AuthorizeStream(context.Background(), admission.Identity, open); !errors.Is(err, ErrAdmissionNotExpected) {
		t.Fatalf("revoked admission accepted: %v", err)
	}
}
