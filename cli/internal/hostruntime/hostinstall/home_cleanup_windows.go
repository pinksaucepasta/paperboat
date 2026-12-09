//go:build windows

package hostinstall

import "errors"

// CleanUserHome is P5's Unix home cleanup (home_cleanup_unix.go). TODO(l9-p6): the Windows uninstall's own home
// cleanup; until then `pb daemon __userdir home-cleanup` refuses on Windows.
func CleanUserHome() error {
	return errors.New("hostinstall: home cleanup is not implemented yet on Windows (l9-p6)")
}
