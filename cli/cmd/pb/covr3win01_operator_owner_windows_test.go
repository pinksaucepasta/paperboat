//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// pathOwner on a real directory must name the process user's SID: operator_gate_windows.go:72-83 reads the
// owner through GetNamedSecurityInfo and returns it for the SYSTEM/Administrators ownership check above it.
// Mutation: returning a well-known SID (or nil with no error) at :83, or querying a different security
// information class at :72, makes the SID string below differ from the token user's SID.
func TestCovR3Win01PathOwnerRealTempDirIsProcessUser(t *testing.T) {
	owner, err := pathOwner(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if owner == nil {
		t.Fatal("pathOwner returned a nil SID with no error for a real temp directory")
	}
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := owner.String(), tokenUser.User.Sid.String(); got != want {
		t.Fatalf("pathOwner(temp dir) = %s, want the current process user's SID %s", got, want)
	}
}

// A missing path must fail as a *os.PathError naming the path and the "read owner" operation, so callers
// branching on fs errors see the path that failed, not a bare syscall error.
// Mutation: dropping the &os.PathError{...} wrap at operator_gate_windows.go:73-74 (returning the raw
// GetNamedSecurityInfo error) makes errors.As fail; changing Op or Path there fails the field asserts.
func TestCovR3Win01PathOwnerMissingPathIsPathError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "covr3win01-missing")
	owner, err := pathOwner(missing)
	if owner != nil {
		t.Fatalf("pathOwner(missing) returned owner %v, want nil", owner)
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("pathOwner(missing) error = %v (%T), want a *os.PathError", err, err)
	}
	if pathErr.Op != "read owner" || pathErr.Path != missing || pathErr.Err == nil {
		t.Fatalf("pathOwner(missing) PathError = %+v, want Op=%q Path=%q with a cause", pathErr, "read owner", missing)
	}
}
