//go:build !darwin && !linux

package managedssh

import "errors"

// ErrAuthorizedKeysConflict means an SSH file Paperboat must read or write is not in the shape it can safely change.
var ErrAuthorizedKeysConflict = errors.New("managed SSH authorized_keys reconciliation conflict")

// OwnAuthorizedKeys serves a Unix container's sshd only.
func OwnAuthorizedKeys(string, uint32) ([]byte, error) { return nil, errors.ErrUnsupported }

type AuthorizedKeysResult struct {
	Changed bool
	Count   int
}
