//go:build windows

package bootstrap

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

func TestEnrollmentTokenFileWindowsProtectedACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment-token.txt")
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP"
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A plain new file inherits its folder's permissions: the refusal must say so, not call it "not a regular file".
	if _, err := ReadEnrollmentTokenFile(path); err == nil || !strings.Contains(err.Error(), "icacls") || !errors.Is(err, ErrInvalid) {
		t.Fatalf("plain file with inherited permissions: %v", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sddl := "D:P(A;;FA;;;SY)"
	if user.User.Sid.String() != "S-1-5-18" {
		sddl += "(A;;FA;;;" + user.User.Sid.String() + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	abs, err := sd.ToAbsolute()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := abs.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, user.User.Sid, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEnrollmentTokenFile(path)
	if err != nil || got != token {
		t.Fatalf("ReadEnrollmentTokenFile() = %q, %v", got, err)
	}
	if got, err := ReadEnrollmentTokenFile(filepath.ToSlash(path)); err != nil || got != token {
		t.Fatalf("forward-slash path: %q, %v", got, err)
	}
	slashed := filepath.ToSlash(filepath.Dir(path))
	for _, unresolved := range []string{slashed + "//enrollment-token.txt", slashed + "/./enrollment-token.txt", slashed + "/x/../enrollment-token.txt", "enrollment-token.txt"} {
		if _, err := ReadEnrollmentTokenFile(unresolved); err == nil || !strings.Contains(err.Error(), "its path must be absolute") {
			t.Fatalf("unresolved path %q: %v", unresolved, err)
		}
	}
	for _, test := range []struct {
		name, dacl string
		accepted   bool
	}{
		{"reordered allow entries", "D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)", user.User.Sid.String() != "S-1-5-18"},
		{"extra reader", sddl + "(A;;FR;;;WD)", false},
		{"partial user rights", "D:P(A;;FR;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(test.dacl)
			if err != nil {
				t.Fatal(err)
			}
			absolute, err := sd.ToAbsolute()
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := absolute.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
				t.Fatal(err)
			}
			_, err = ReadEnrollmentTokenFile(path)
			if (err == nil) != test.accepted {
				t.Fatalf("accepted=%t, want %t", err == nil, test.accepted)
			}
		})
	}
	if err := ConsumeEnrollmentTokenFile(filepath.ToSlash(path)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("token file still exists: %v", err)
	}
}

// An elevated administrator's token file may belong to the Administrators group and grant only administrators; no
// other owner or reader is accepted with it.
func TestEnrollmentTokenFileWindowsAdministratorsOwned(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires an elevated administrator")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP"
	me := user.User.Sid.String()
	for _, test := range []struct {
		name, sddl string
		accepted   bool
	}{
		{"administrators only", "O:BAD:P(A;;FA;;;BA)", true},
		{"administrators and system", "O:BAD:P(A;;FA;;;BA)(A;;FA;;;SY)", true},
		{"invoking account and system", "O:BAD:P(A;;FA;;;" + me + ")(A;;FA;;;SY)", true},
		{"own file for administrators", "O:" + me + "D:P(A;;FA;;;BA)", true},
		{"users can read", "O:BAD:P(A;;FA;;;BA)(A;;FR;;;BU)", false},
		{"everyone can read", "O:BAD:P(A;;FA;;;BA)(A;;FR;;;WD)", false},
		{"partial rights", "O:BAD:P(A;;FR;;;BA)", false},
		{"nobody", "O:BAD:P", false},
		{"inherited", "O:BAD:(A;;FA;;;BA)", false},
		{"another owner", "O:BUD:P(A;;FA;;;BA)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "enrollment-token.txt")
			if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
				t.Fatal(err)
			}
			descriptor, err := windows.SecurityDescriptorFromString(test.sddl)
			if err != nil {
				t.Fatal(err)
			}
			owner, _, err := descriptor.Owner()
			if err != nil {
				t.Fatal(err)
			}
			dacl, _, err := descriptor.DACL()
			if err != nil {
				t.Fatal(err)
			}
			protection := windows.SECURITY_INFORMATION(windows.PROTECTED_DACL_SECURITY_INFORMATION)
			if test.name == "inherited" {
				protection = windows.UNPROTECTED_DACL_SECURITY_INFORMATION
			}
			if err := windowssecurity.WithRestorePrivilege(func() error {
				return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|protection, owner, nil, dacl, nil)
			}); err != nil {
				t.Fatal(err)
			}
			got, err := ReadEnrollmentTokenFile(path)
			if test.accepted && (err != nil || got != token) || !test.accepted && !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted=%t, want %t: %v", err == nil, test.accepted, err)
			}
		})
	}
}
