//go:build !linux && !darwin

package hostinstall

import "context"

// RecoverInterrupted: the Windows installer is another transaction (paperboat_service_windows.go).
func RecoverInterrupted(context.Context) (bool, error) { return false, nil }
