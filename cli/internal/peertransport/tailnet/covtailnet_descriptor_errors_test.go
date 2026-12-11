package tailnet

import (
	"errors"
	"testing"
)

// After Close, Descriptor must refuse as ErrAuthority (authorityClosedError),
// never as ErrAdmission, and mint nothing.
func TestCovTailnetDescriptorAfterCloseIsErrAuthority(t *testing.T) {
	a, cfg, priv, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, priv, cfg)); err != nil {
		t.Fatal(err)
	}
	if descriptor, err := a.Descriptor("machine_test"); err != nil || descriptor == "" {
		t.Fatalf("usable authority Descriptor = %q, %v; want a minted descriptor", descriptor, err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	descriptor, err := a.Descriptor("machine_test")
	if descriptor != "" {
		t.Fatalf("closed authority Descriptor = %q, want empty", descriptor)
	}
	if !errors.Is(err, ErrAuthority) {
		t.Fatalf("closed authority Descriptor error = %v, want ErrAuthority", err)
	}
	if errors.Is(err, ErrAdmission) {
		t.Fatalf("closed authority Descriptor error = %v, must not classify as ErrAdmission", err)
	}
	var closed authorityClosedError
	if !errors.As(err, &closed) {
		t.Fatalf("closed authority Descriptor error = %T, want authorityClosedError", err)
	}
}

// A machine authority listens; it must refuse to mint a client descriptor for
// any peer, classified as ErrAuthority (authorityRoleError), not ErrAdmission.
func TestCovTailnetMachineAuthorityDescriptorIsErrAuthority(t *testing.T) {
	a, cfg, priv, _ := networkTestAuthority(t)
	cfg.Self.Role, cfg.Self.MachineID, cfg.Self.MachineGeneration = "machine", cfg.Self.EndpointID, 1
	a.options.Self = cfg.Self
	cfg.Peers[0].Scopes = []NetworkScope{{ResourceKind: "machine_network", ResourceID: "network_pair", ResourceGeneration: 1, Capability: "connect", Direction: "dial", Port: 443, ExpiresAt: 0}}
	if err := a.Apply(t.Context(), networkToken(t, priv, cfg)); err != nil {
		t.Fatal(err)
	}
	descriptor, err := a.Descriptor("machine_test")
	if descriptor != "" {
		t.Fatalf("machine authority Descriptor = %q, want empty", descriptor)
	}
	if !errors.Is(err, ErrAuthority) {
		t.Fatalf("machine authority Descriptor error = %v, want ErrAuthority", err)
	}
	if errors.Is(err, ErrAdmission) {
		t.Fatalf("machine authority Descriptor error = %v, must not classify as ErrAdmission", err)
	}
	var role authorityRoleError
	if !errors.As(err, &role) {
		t.Fatalf("machine authority Descriptor error = %T, want authorityRoleError", err)
	}
}
