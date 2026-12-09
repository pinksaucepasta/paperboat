//go:build windows

package adminapi

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestAdminPipeDescriptorCheck(t *testing.T) {
	good := []string{pipeSDDL, "O:BAD:P(A;;GA;;;SY)(A;;GA;;;BA)"}
	bad := []string{
		"O:SYD:P(A;;GA;;;SY)(A;;GWGR;;;AU)",    // AU may create instances
		"O:SYD:P(A;;GA;;;SY)(A;;GA;;;WD)",      // Everyone full
		"O:S-1-5-21-1-2-3-1001D:P(A;;GA;;;SY)", // owned by an ordinary account
	}
	for _, sddl := range good {
		descriptor, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkAdminPipeDescriptor(descriptor); err != nil {
			t.Errorf("%s: refused: %v", sddl, err)
		}
	}
	for _, sddl := range bad {
		descriptor, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkAdminPipeDescriptor(descriptor); err == nil {
			t.Errorf("%s: accepted", sddl)
		}
	}
}

func TestRoleForClient(t *testing.T) {
	previous := installSID
	t.Cleanup(func() { installSID = previous })
	installSID = func() (string, error) { return "S-1-5-21-1-2-3-1001", nil }
	cases := []struct {
		identity clientIdentity
		want     Role
	}{
		{clientIdentity{SID: systemSID.String()}, RoleAdmin},
		{clientIdentity{SID: "S-1-5-21-1-2-3-1002", Administrator: true}, RoleAdmin},
		{clientIdentity{SID: "S-1-5-21-1-2-3-1001"}, RoleUser},
		{clientIdentity{SID: "S-1-5-21-1-2-3-1002"}, RoleOther},
	}
	for _, c := range cases {
		if got := roleForClient(c.identity); got != c.want {
			t.Errorf("%+v: want %s, got %s", c.identity, c.want, got)
		}
	}
	installSID = func() (string, error) { return "", errors.New("not installed") }
	if got := roleForClient(clientIdentity{SID: "S-1-5-21-1-2-3-1001"}); got != RoleOther {
		t.Errorf("no record: want other, got %s", got)
	}
}
