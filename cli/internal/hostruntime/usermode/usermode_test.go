package usermode

import (
	"os"
	"testing"
)

func TestTrustedOwnerByMode(t *testing.T) {
	old := euid
	t.Cleanup(func() { euid = old })
	for _, tc := range []struct {
		name     string
		euid     int
		env      string
		owner    uint32
		trusted  bool
		ownerUID int
		userMode bool
	}{
		{"root trusts root", 0, "", 0, true, 0, false},
		{"root never trusts a user, even with the flag", 0, "1", 1000, false, 0, false},
		{"non-root without the flag keeps requiring root", 1000, "", 1000, false, 0, false},
		{"user mode trusts root", 1000, "1", 0, true, 1000, true},
		{"user mode trusts itself", 1000, "1", 1000, true, 1000, true},
		{"user mode never trusts another user", 1000, "1", 1001, false, 1000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			euid = func() int { return tc.euid }
			t.Setenv(Env, tc.env)
			if got := TrustedOwner(tc.owner); got != tc.trusted {
				t.Fatalf("TrustedOwner(%d) = %t; want %t", tc.owner, got, tc.trusted)
			}
			if Enabled() != tc.userMode || OwnerUID() != tc.ownerUID {
				t.Fatalf("Enabled() = %t, OwnerUID() = %d; want %t, %d", Enabled(), OwnerUID(), tc.userMode, tc.ownerUID)
			}
		})
	}
	_ = os.Getenv
}
