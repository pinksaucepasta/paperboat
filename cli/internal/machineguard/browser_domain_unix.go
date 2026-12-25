//go:build linux || darwin

package machineguard

import "strconv"

func validBrowserDomainOwner(owner string) bool {
	uid, err := strconv.ParseUint(owner, 10, 32)
	return err == nil && strconv.FormatUint(uid, 10) == owner
}
