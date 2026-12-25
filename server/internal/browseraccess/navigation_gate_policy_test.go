package browseraccess

import (
	"errors"
	"testing"
)

// A gated (Free, managed edge) public route takes any sign-in audience but never
// "public"; an ungated (paid, self-hosted) one keeps exactly the rules it had, so a paid tunnel may stay public.
func TestNavigationGatePolicyRules(t *testing.T) {
	if err := ensurePolicyEdgeMode("tunnel", "public", AudiencePublic, true); !errors.Is(err, ErrPlanBrowserPublic) {
		t.Fatalf("gated public: %v", err)
	}
	for _, audience := range []string{AudienceOwner, AudienceSpecificEmails, AudienceEmailDomain} {
		for _, gated := range []bool{true, false} {
			if err := ensurePolicyEdgeMode("tunnel", "public", audience, gated); err != nil {
				t.Fatalf("%s, gated %v: %v", audience, gated, err)
			}
		}
	}
	if err := ensurePolicyEdgeMode("tunnel", "public", AudiencePublic, false); err != nil {
		t.Fatalf("paid public: %v", err)
	}
	if err := ensurePolicyEdgeMode("tunnel", "team", AudienceSpecificEmails, false); !errors.Is(err, ErrPolicyWidening) {
		t.Fatalf("team tunnel widening: %v", err)
	}
}
