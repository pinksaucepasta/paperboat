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
	if _, err := validatedServiceQueryOwner(ServiceName, owner.String()); err != nil {
		t.Fatal(err)
	}
	generation := strings.Repeat("a", 32)
	if _, err := validatedServiceQueryOwner(ServiceName+"-"+generation, owner.String()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ServiceName + "-" + generation + "-extra", ServiceName + "-u000000000000000000000000-" + generation} {
		if _, err := validatedServiceQueryOwner(name, owner.String()); err == nil {
			t.Fatal("foreign generation accepted owner permission grant")
		}
	}
	if _, err := validatedServiceQueryOwner(ServiceName+"-u000000000000000000000000", owner.String()); err == nil {
		t.Fatal("foreign service accepted owner permission grant")
	}
}

// The managed SSH services belong to the installed owner: no other account is granted anything on them.
func TestServiceQueryOwnerIsBoundToTheInstalledOwner(t *testing.T) {
	previous := InstalledOwnerSID
	t.Cleanup(func() { InstalledOwnerSID = previous })
	const installed, other = "S-1-5-21-111-222-333-1001", "S-1-5-21-111-222-333-1002"
	generation := ServiceName + "-" + strings.Repeat("a", 32)
	InstalledOwnerSID = func() (string, error) { return installed, nil }
	for _, name := range []string{ServiceName, generation} {
		if _, err := validatedServiceQueryOwner(name, installed); err != nil {
			t.Fatalf("%s refused the installed owner: %v", name, err)
		}
		if _, err := validatedServiceQueryOwner(name, other); !errors.Is(err, ErrServiceOwnership) {
			t.Fatalf("%s accepted another account: %v", name, err)
		}
	}
	unreadable := errors.New("record unreadable")
	InstalledOwnerSID = func() (string, error) { return "", unreadable }
	if _, err := validatedServiceQueryOwner(ServiceName, installed); !errors.Is(err, unreadable) {
		t.Fatalf("unprovable installation record error = %v", err)
	}
	InstalledOwnerSID = nil
	if _, err := validatedServiceQueryOwner(ServiceName, installed); !errors.Is(err, ErrServiceOwnership) {
		t.Fatalf("no record reader error = %v", err)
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
	if err := InstallService(ctx, *nativeQueryService, *nativeQueryWrapper, *nativeQueryBinary, *nativeQueryConfig, *nativeQueryOwner); err != nil {
		t.Fatal(err)
	}
}
