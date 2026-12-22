//go:build !darwin

package machineservices

import (
	"context"
	"sync"
)

// listenerNames asks ListenerOwner for every port at once.
func listenerNames(_ context.Context, ports []uint16) map[uint16]string {
	names := make([]string, len(ports))
	var owners sync.WaitGroup
	for index, port := range ports {
		owners.Go(func() { names[index], _, _ = ListenerOwner(port) })
	}
	owners.Wait()
	result := make(map[uint16]string, len(ports))
	for index, port := range ports {
		if names[index] != "" {
			result[port] = names[index]
		}
	}
	return result
}
