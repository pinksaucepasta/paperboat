//go:build !windows

package main

import (
	"context"
)

func manageWindowsConfigService(context.Context, string, bool) (bool, error) { return false, nil }

// requireSystemService fails when paperboatd is not installed.
func requireSystemService(context.Context) error { return requireInstalled() }
