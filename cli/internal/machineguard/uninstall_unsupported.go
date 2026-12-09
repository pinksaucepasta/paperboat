//go:build !linux && !darwin && !windows

package machineguard

import "context"

func Purge(context.Context) error { return ErrUnsupported }
