//go:build !windows

package elevation

import "context"

func RunRuntimeService(context.Context, string, string, any) error { return ErrUnsupported }

func LaunchDetached(context.Context, string, []string) error { return ErrUnsupported }

func IsCurrentProcessElevated() bool { return false }

func IsParentProcessElevated() bool { return false }

// RerunElevated is Windows only.
func RerunElevated(context.Context, string, []string) (int, error) { return -1, ErrUnsupported }

// WatchElevatingParent is Windows-only (a UAC re-run's child watches its caller).
func WatchElevatingParent(func()) {}
