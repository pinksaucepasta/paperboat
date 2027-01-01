//go:build !linux && !darwin

package containers

import "errors"

func diskSpace(string) (total, free uint64, err error) {
	return 0, 0, errors.New("pbh reads disk space on Linux and macOS only")
}
