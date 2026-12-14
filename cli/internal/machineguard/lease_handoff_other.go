//go:build !linux

package machineguard

func leaseFDName(*guardedLease) string   { return "" }
func storeLease(*guardedLease) error     { return nil }
func forgetLease(*guardedLease)          {}
func preservable(*guardedLease) bool     { return false }
func (g *guardServer) restoreInherited() {}

// AdoptInherited has nothing to take: no descriptor store hands sockets to paperboatd here.
func AdoptInherited() {}
