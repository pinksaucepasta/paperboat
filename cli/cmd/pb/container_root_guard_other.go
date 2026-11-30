//go:build !linux

package main

import "github.com/spf13/cobra"

// containerRootGuard: containers with a foreground Paperboat service are Linux only.
func containerRootGuard(*cobra.Command) error { return nil }
