//go:build windows

package sessionowner

import (
	"errors"
	"os"
)

// validateDescriptorCustody accepts a descriptor SYSTEM published (the login user may only read it) or one the login
// user's own sessions process published (only that user, SYSTEM and Administrators may touch it).
func validateDescriptorCustody(path string, _ os.FileInfo, d Descriptor) error {
	err := custody(path, d.OwnerSID, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;"+d.OwnerSID+")", ownerDescriptorDACL(d.OwnerSID))
	if err != nil && !errors.Is(err, ErrInvalid) {
		return errors.Join(ErrInvalid, err)
	}
	return err
}
