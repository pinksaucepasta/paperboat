//go:build linux || darwin

package machineguard

import (
	"errors"
	"fmt"
	"net"
	"os"
)

func attributedToSelf(accepted net.Conn) error {
	uid, err := ConnectionOwnerUID(accepted)
	if err == nil && uid != uint32(os.Geteuid()) {
		err = fmt.Errorf("attributed to uid %d", uid)
	}
	return err
}

func portInUse(err error) bool { return errors.Is(classifyProtectedBindError(err), ErrPortInUse) }
