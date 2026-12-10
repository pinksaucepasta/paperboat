//go:build !windows

package main

import "context"

// Linux and macOS install no managed sshd of their own.
func managedSSHInstallWarnings() []string { return nil }

// managedSSHRunning: Linux and macOS have no managed sshd of their own to be down.
func managedSSHRunning(context.Context) bool { return true }
