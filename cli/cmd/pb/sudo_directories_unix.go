//go:build linux || darwin

package main

import "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"

// Before main reads any user directory, a pb run through sudo leaves the caller's directories.
func init() { hostinstall.UseOwnDirectoriesUnderSudo() }
