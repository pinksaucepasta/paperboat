//go:build windows

package elevation

import (
	"encoding/json"
	"testing"
	"time"
)

func TestBrowserDomainServiceElevationIsAllowlistedAndRequiresPayload(t *testing.T) {
	if !validOperationAction(OperationRuntimeService, ActionBrowserDomain) {
		t.Fatal("browser-domain action is not allowlisted for runtime-service elevation")
	}
	// Restored negative from 5de27f71b6 (report §4 T3): the two-action allowlist must refuse every other
	// operation, openssh included, or elevation widens silently.
	if validOperationAction("openssh", ActionBrowserDomain) {
		t.Fatal("browser-domain action is allowlisted for OpenSSH elevation")
	}
	if !actionNeedsPayload(OperationRuntimeService, ActionBrowserDomain) {
		t.Fatal("browser-domain action does not require a payload")
	}
	if got := operationDuration(OperationRuntimeService, ActionBrowserDomain); got != RuntimeActivationDuration {
		t.Fatalf("browser-domain action duration = %s, want %s", got, RuntimeActivationDuration)
	}

	now := time.Now().UTC()
	request := Request{
		Schema:     SchemaV1,
		RequestID:  "browser-domain",
		OwnerSID:   "S-1-5-21-1-2-3-1001",
		Operation:  OperationRuntimeService,
		Action:     ActionBrowserDomain,
		Payload:    json.RawMessage(`{"owner":"S-1-5-21-1-2-3-1001","domain":"apps.local.example.test"}`),
		CancelPath: `C:\cancel`,
		CreatedAt:  now,
		ExpiresAt:  now.Add(RuntimeActivationDuration),
	}
	if err := validateRequest(request); err != nil {
		t.Fatalf("valid browser-domain request rejected: %v", err)
	}

	request.Payload = nil
	if err := validateRequest(request); err == nil {
		t.Fatal("accepted browser-domain request without payload")
	}
	request.Payload = json.RawMessage(`{"owner":"S-1-5-21-1-2-3-1001","domain":"apps.local.example.test"}`)
	request.OwnerSID = ""
	if err := validateRequest(request); err == nil {
		t.Fatal("accepted browser-domain request without requester owner SID")
	}
}
