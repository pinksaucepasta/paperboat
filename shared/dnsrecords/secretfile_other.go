//go:build !linux

package dnsrecords

import "errors"

// secretFile is only on Linux, where Paperboat's server and pbh run.
func secretFile(string) (string, error) {
	return "", errors.New("this DNS company works on Linux only")
}
