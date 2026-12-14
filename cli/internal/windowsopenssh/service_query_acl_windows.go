//go:build windows

package windowsopenssh

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// installedOwnerSID reads the login user's SID from the protected install record (statedir.ReadInstall: SYSTEM or
// Administrators own it). The elevated install writes the record before PaperboatSshd is set up.
var installedOwnerSID = func() (string, error) {
	record, err := statedir.ReadInstall()
	return record.SID, err
}

// validatedServiceQueryOwner admits only PaperboatSshd and the account the install record names: that SID is granted
// query rights on the service and its sshd process, so a caller can never hand those to another account. A foreign
// service image is refused separately (ownedServiceImage, refuseForeignService).
func validatedServiceQueryOwner(serviceName, ownerSID string) (*windows.SID, error) {
	owner, err := windows.StringToSid(ownerSID)
	if err != nil || owner == nil || !owner.IsValid() {
		return nil, ErrInvalidConfig
	}
	if !strings.EqualFold(serviceName, ServiceName) {
		return nil, ErrServiceOwnership
	}
	installed, err := installedOwnerSID()
	if err != nil {
		return nil, fmt.Errorf("%w: reading the install record: %w", ErrServiceOwnership, err)
	}
	if !strings.EqualFold(installed, owner.String()) {
		return nil, fmt.Errorf("%w: %s is not the account Paperboat is installed for", ErrServiceOwnership, owner)
	}
	return owner, nil
}

func serviceOwnerQueryACL(existing *windows.ACL, owner *windows.SID) (*windows.ACL, error) {
	if existing == nil || owner == nil || !owner.IsValid() {
		return nil, ErrServiceOwnership
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.SERVICE_QUERY_CONFIG | windows.SERVICE_QUERY_STATUS,
		AccessMode:        windows.GRANT_ACCESS, Inheritance: windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(owner)},
	}}, existing)
	// TrusteeValue is a uintptr: the GC does not see owner through it.
	runtime.KeepAlive(owner)
	return acl, err
}

func serviceDACLString(acl *windows.ACL) (string, error) {
	if acl == nil {
		return "", ErrServiceOwnership
	}
	descriptor, err := windows.NewSecurityDescriptor()
	if err != nil {
		return "", err
	}
	if err := descriptor.SetDACL(acl, true, false); err != nil {
		return "", err
	}
	value := descriptor.String()
	// The descriptor stores acl as a raw pointer the GC does not see.
	runtime.KeepAlive(acl)
	return value, nil
}

// Grant only observation rights on this owner's already-verified service.
// Merge preserves SYSTEM/admin and all other existing ACEs; preflight never
// receives start/stop, configuration mutation or service-DACL authority.
func grantServiceOwnerQuery(handle windows.Handle, serviceName, ownerSID string) error {
	owner, err := validatedServiceQueryOwner(serviceName, ownerSID)
	if err != nil {
		return err
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read managed SSH service permissions: %w", err)
	}
	existing, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	merged, err := serviceOwnerQueryACL(existing, owner)
	if err != nil {
		return err
	}
	expected, err := serviceDACLString(merged)
	if err != nil {
		return err
	}
	current, err := serviceDACLString(existing)
	if err != nil {
		return err
	}
	if current == expected {
		return nil
	}
	if err := windows.SetSecurityInfo(handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION, nil, nil, merged, nil); err != nil {
		return fmt.Errorf("grant owner managed SSH service query: %w", err)
	}
	verified, err := windows.GetSecurityInfo(handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	actual, _, err := verified.DACL()
	if err != nil {
		return err
	}
	actualString, err := serviceDACLString(actual)
	if err != nil {
		return err
	}
	if actualString != expected {
		return ErrServiceOwnership
	}
	return nil
}
