//go:build !darwin && !linux

package machineguard

import "context"

// Windows has one auto-proxy setting per user, which hostd sets.
func (g *guardServer) startLeasePAC(context.Context) func() { return func() {} }

func (g *guardServer) loginUser(string) bool { return true }
