//go:build !linux

package nodemetrics

import "errors"

// Sample needs Linux, which every managed machine runs.
func (s *HostSampler) Sample() (HostUsage, error) {
	return HostUsage{}, errors.New("machine usage needs Linux")
}
