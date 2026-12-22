//go:build windows

package runtime

import (
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"golang.org/x/sys/windows"
)

func validateIndependentAccount(d sessionowner.Descriptor) error {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return errors.Join(sessionowner.ErrInvalid, err)
	}
	if user == nil || user.User.Sid == nil || user.User.Sid.String() != d.OwnerSID {
		return sessionowner.ErrInvalid
	}
	return nil
}

// listenSeed names the account whose runtime port range hostd uses: its SID.
func listenSeed() (string, error) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}
