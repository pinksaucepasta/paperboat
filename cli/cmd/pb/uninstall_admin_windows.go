//go:build windows

package main

import "github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"

func currentProcessIsAdmin() bool { return elevation.IsCurrentProcessElevated() }
