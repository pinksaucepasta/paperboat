//go:build linux || darwin

package runtime

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"os"
	"strconv"
)

func validateIndependentAccount(d sessionowner.Descriptor) error {
	if d.UID != os.Geteuid() || d.GID != os.Getegid() || d.OwnerSID != "" {
		return sessionowner.ErrInvalid
	}
	return nil
}

// listenSeed names the account whose runtime port range hostd uses: its uid, by which machineservices knows
// another account's Paperboat listener.
func listenSeed() (string, error) { return strconv.Itoa(os.Geteuid()), nil }
