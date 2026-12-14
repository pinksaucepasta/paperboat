//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"flag"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestServiceOwnerQueryACLPreservesExistingRights(t *testing.T) {
	owner, _ := windows.StringToSid("S-1-5-21-111-222-333-1001")
	original := "D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;CCLCSWLOCRRC;;;IU)(A;;CCLCSWLOCRRC;;;SU)"
	descriptor, err := windows.SecurityDescriptorFromString(original)
	if err != nil {
		t.Fatal(err)
	}
	existing, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	merged, err := serviceOwnerQueryACL(existing, owner)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := serviceDACLString(merged)
	if err != nil {
		t.Fatal(err)
	}
	expectedDescriptor, err := windows.SecurityDescriptorFromString(original + "(A;;CCLC;;;" + owner.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	entries := func(s string) []string { parts := strings.Split(s, "(")[1:]; sort.Strings(parts); return parts }
	if !reflect.DeepEqual(entries(actual), entries(expectedDescriptor.String())) {
		t.Fatalf("service query grant changed unrelated permissions: %s", actual)
	}
	repeated, err := serviceOwnerQueryACL(merged, owner)
	if err != nil {
		t.Fatal(err)
	}
	repeatedString, err := serviceDACLString(repeated)
	if err != nil || repeatedString != actual {
		t.Fatal("service query grant is not idempotent")
	}
	installedFor(t, owner.String())
	if _, err := validatedServiceQueryOwner(ServiceName, owner.String()); err != nil {
		t.Fatal(err)
	}
	// One PaperboatSshd: the old per-release generation names are foreign services now.
	generation := strings.Repeat("a", 32)
	for _, name := range []string{ServiceName + "-" + generation, ServiceName + "-" + generation + "-extra", ServiceName + "-u000000000000000000000000-" + generation} {
		if _, err := validatedServiceQueryOwner(name, owner.String()); err == nil {
			t.Fatalf("%s accepted owner permission grant", name)
		}
	}
	if _, err := validatedServiceQueryOwner(ServiceName+"-u000000000000000000000000", owner.String()); err == nil {
		t.Fatal("foreign service accepted owner permission grant")
	}
}

// 2026.12.11.0: every fresh Windows install failed openssh_service_ownership_conflict, because the owner check
// asked a reader that only a deleted init() registered. The reader is now this package's own (the install record),
// so the account it names on PaperboatSshd is accepted; another account, an unreadable record, any other service or
// a malformed SID is refused, so query rights on the service and sshd never reach a second account.
func TestServiceQueryOwnerIsTheInstalledAccount(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner := user.User.Sid.String()
	installedFor(t, owner)
	if _, err := validatedServiceQueryOwner(ServiceName, owner); err != nil {
		t.Fatalf("%s refused its own owner %s: %v", ServiceName, owner, err)
	}
	if _, err := validatedServiceQueryOwner(ServiceName, "S-1-5-21-1-2-3-1002"); !errors.Is(err, ErrServiceOwnership) {
		t.Fatalf("an account the install record does not name was accepted: %v", err)
	}
	for _, name := range []string{"sshd", "OpenSSHd", ServiceName + "-other", ""} {
		if _, err := validatedServiceQueryOwner(name, owner); !errors.Is(err, ErrServiceOwnership) {
			t.Fatalf("foreign service %q accepted: %v", name, err)
		}
	}
	for _, sid := range []string{"", "alice", "S-1-5-21-x"} {
		if _, err := validatedServiceQueryOwner(ServiceName, sid); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("owner %q accepted: %v", sid, err)
		}
	}
	installedOwnerSID = func() (string, error) { return "", errors.New("no install record") }
	if _, err := validatedServiceQueryOwner(ServiceName, owner); !errors.Is(err, ErrServiceOwnership) {
		t.Fatalf("an unreadable install record was accepted: %v", err)
	}
}

var nativeQueryOwner = flag.String("task39-ssh-owner", "", "task native SSH service owner SID")
var nativeQueryService = flag.String("task39-ssh-service", "", "task native SSH service name")
var nativeQueryWrapper = flag.String("task39-ssh-wrapper", "", "task native SSH wrapper path")
var nativeQueryBinary = flag.String("task39-ssh-binary", "", "task native sshd path")
var nativeQueryConfig = flag.String("task39-ssh-config", "", "task native sshd config path")

// Run elevated against only an explicit task-owned existing installation. This
// uses the production install/repair permission path; the caller then executes
// CheckLoopbackHealth as the actual unelevated owner in a separate process.
func TestNativeManagedSSHOwnerServiceQueryAccess(t *testing.T) {
	if *nativeQueryOwner == "" {
		t.Skip("explicit task-owned native service required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	installedFor(t, *nativeQueryOwner)
	if err := InstallService(ctx, *nativeQueryService, *nativeQueryWrapper, *nativeQueryBinary, *nativeQueryConfig, *nativeQueryOwner); err != nil {
		t.Fatal(err)
	}
}
