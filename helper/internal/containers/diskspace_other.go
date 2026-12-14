//go:build !linux

package containers

import "errors"

func diskSpace(string) (total, free uint64, err error) {
	return 0, 0, errors.New("pbh reads disk space on Linux only")
}
