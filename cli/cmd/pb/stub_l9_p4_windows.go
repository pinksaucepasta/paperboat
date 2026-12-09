//go:build windows

package main

import "github.com/spf13/cobra"

// stubRootUninstall stands in for hostinstall.Uninstall(ctx) until P6 lands (L9 removes this file); today the
// Windows product removal step does the work.
func stubRootUninstall(*cobra.Command) ([]string, error) { return nil, nil }
