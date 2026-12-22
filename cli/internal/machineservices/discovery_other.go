//go:build !darwin && !linux && !windows

package machineservices

import "context"

func ephemeralFrom() int { return 49152 }

func snapshot(context.Context) ([]Service, error) { return nil, ErrDiscoveryUnavailable }
